//go:build integration

package routes

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/crypto/bcrypt"
)

// The provider protocol is covered separately. This fixture starts immediately
// after verified callback handling, then uses the real completion/session APIs,
// signed cookies, session repository, membership authorizer and disposable Mongo.
type ssoHTTPFixture struct {
	mongo                              *testmongo.Fixture
	app                                *fiber.App
	server                             *httptest.Server
	user, tenant, connection, identity primitive.ObjectID
}

func newSSOHTTPFixture(t *testing.T) *ssoHTTPFixture {
	t.Helper()
	f := &ssoHTTPFixture{mongo: testmongo.New(t), user: primitive.NewObjectID(), tenant: primitive.NewObjectID(), connection: primitive.NewObjectID(), identity: primitive.NewObjectID()}
	for key, value := range map[string]string{
		"TENANT_JWT_SECRET": strings.Repeat("sso-http-test-key-", 3), "NODE_ENV": "development",
		"MANAGEMENT_SSO_ENCRYPTION_KEY": base64.StdEncoding.EncodeToString([]byte(strings.Repeat("s", 32))),
		"MANAGEMENT_SSO_CALLBACK_URL":   "https://api.example.test/api/v1/tenant/auth/sso/callback",
		"MANAGEMENT_SSO_PANEL_URL":      "https://panel.example.test/auth/sso/callback", "MANAGEMENT_SSO_ALLOWED_HOSTS": "idp.example.test",
	} {
		t.Setenv(key, value)
	}
	cfg := configs.GetAppConfig()
	prior := cfg.CorsWhitelist
	cfg.CorsWhitelist = []string{"https://panel.example.test"}
	t.Cleanup(func() { cfg.CorsWhitelist = prior })
	t.Cleanup(controllers.OverrideCollaborationDatabase(f.mongo.DB))
	t.Cleanup(configs.OverrideIntegrationDatabase(f.mongo.DB))
	repo := repositories.NewAuthSessionRepositoryWithCollection(f.mongo.DB.Collection("auth_sessions"))
	t.Cleanup(middlewares.OverrideManagementSessionValidator(func(ctx context.Context, p models.ManagementPrincipal) error {
		return repo.ValidateManagementFamily(ctx, p, time.Now())
	}))
	priorAuthorizer := routeManagementAuthorizer
	routeManagementAuthorizer = services.NewManagementAuthorizationService(repositories.NewManagementMembershipRepositoryWithDatabase(f.mongo.DB))
	t.Cleanup(func() { routeManagementAuthorizer = priorAuthorizer })
	password, err := bcrypt.GenerateFromPassword([]byte("current-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		collection string
		doc        any
	}{
		{"users", bson.M{"_id": f.user, "email": "owner@example.test", "normalizedEmail": "owner@example.test", "password": string(password), "isActive": true}},
		{"tenants", models.Tenant{ID: f.tenant, Name: "Company", Slug: "company", Plan: models.PlanPro, IsActive: true, OwnerUserID: f.user}},
		{"tenant_memberships", models.TenantMembership{ID: primitive.NewObjectID(), UserID: f.user, TenantID: f.tenant, Roles: []string{models.TenantRoleOwner}, Status: models.MembershipStatusActive}},
		{"management_sso_connections", models.ManagementSSOConnection{ID: f.connection, TenantID: f.tenant, Issuer: "https://idp.example.test", ClientID: "client", Enabled: true, Version: 1}},
		{"management_sso_identities", models.ManagementSSOIdentity{ID: f.identity, UserID: f.user, TenantID: f.tenant, ConnectionID: f.connection, Subject: "stable-subject"}},
	} {
		if _, err := f.mongo.DB.Collection(item.collection).InsertOne(f.mongo.Ctx, item.doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.EnsureIndexes(f.mongo.Ctx); err != nil {
		t.Fatal(err)
	}
	if err := repositories.EnsureManagementSSOIndexes(f.mongo.Ctx, f.mongo.DB); err != nil {
		t.Fatal(err)
	}
	f.app = fiber.New()
	TenantAuthRoutes(f.app)
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, err := f.app.Test(r, 10000)
		if err != nil {
			http.Error(w, "test request failed", 500)
			return
		}
		defer response.Body.Close()
		for name, values := range response.Header {
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}))
	t.Cleanup(f.server.Close)
	return f
}
func (f *ssoHTTPFixture) continuation(t *testing.T) []*http.Cookie {
	t.Helper()
	browser, ticket := primitive.NewObjectID().Hex()+strings.Repeat("b", 19), primitive.NewObjectID().Hex()+strings.Repeat("t", 19)
	hash := func(value string) string {
		sum := sha256.Sum256([]byte("autotable-sso-v1:" + value))
		return hex.EncodeToString(sum[:])
	}
	flow := models.ManagementSSOFlow{ID: hash(ticket), BrowserHash: hash(browser), Kind: "complete", UserID: f.user, TenantID: f.tenant, ConnectionID: f.connection, ConnectionVersion: 1, IdentityID: f.identity, ExpiresAt: time.Now().Add(5 * time.Minute)}
	if _, err := f.mongo.DB.Collection("management_sso_flows").InsertOne(f.mongo.Ctx, flow); err != nil {
		t.Fatal(err)
	}
	return []*http.Cookie{{Name: utils.SSOCookieName("browser"), Value: browser, Path: "/"}, {Name: utils.SSOCookieName("completion"), Value: ticket, Path: "/"}}
}
func (f *ssoHTTPFixture) client(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(f.server.URL)
	jar.SetCookies(u, f.continuation(t))
	return &http.Client{Jar: jar, Timeout: 10 * time.Second}
}
func (f *ssoHTTPFixture) call(t *testing.T, client *http.Client, method, path, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://panel.example.test")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return response, data
}
func TestSSOHTTPCompletionSurvivesPanelSessionVerification(t *testing.T) {
	f := newSSOHTTPFixture(t)
	client := f.client(t)
	response, data := f.call(t, client, "POST", "/api/v1/tenant/auth/sso/complete", `{}`)
	if response.StatusCode != 200 {
		t.Fatalf("complete %d: %s", response.StatusCode, data)
	}
	for _, path := range []string{"/api/v1/tenant/auth/session", "/api/v1/tenant/auth/me"} {
		response, data = f.call(t, client, "GET", path, "")
		if response.StatusCode != 200 || response.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %d: %s", path, response.StatusCode, data)
		}
		if !strings.Contains(string(data), f.user.Hex()) {
			t.Fatalf("%s missing authenticated user: %s", path, data)
		}
	}
	// Losing the identity binding must still invalidate both paths.
	if _, err := f.mongo.DB.Collection("management_sso_identities").DeleteOne(f.mongo.Ctx, bson.M{"_id": f.identity}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/tenant/auth/session", "/api/v1/tenant/auth/me"} {
		response, data = f.call(t, client, "GET", path, "")
		if response.StatusCode != 401 {
			t.Fatalf("revoked %s %d: %s", path, response.StatusCode, data)
		}
	}
}
func TestSSOPanelLiveSessionJourney(t *testing.T) {
	panel := os.Getenv("AUTOTABLE_TENANT_PANEL_DIR")
	if panel == "" {
		t.Skip("set AUTOTABLE_TENANT_PANEL_DIR to run the panel against the real disposable API")
	}
	f := newSSOHTTPFixture(t)
	cookies := f.continuation(t)
	values := make(map[string]string)
	for _, cookie := range cookies {
		values[cookie.Name] = cookie.Value
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "yarn", "test", "src/navigation/PrivateRoutes.sso.integration.test.tsx", "--maxWorkers=1", "--minWorkers=1")
	command.Dir = panel
	command.Env = append(os.Environ(), "AUTOTABLE_SSO_TEST_API="+f.server.URL+"/api/v1", "AUTOTABLE_SSO_TEST_COOKIES="+string(encoded))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("live panel session journey failed: %v\n%s", err, output)
	}
	t.Log(string(output))
}

func configureSSOInvitationTest(t *testing.T, f *ssoHTTPFixture) {
	t.Helper()
	for key, value := range map[string]string{
		"COLLABORATION_MEMBERS_ENABLED": "true", "COLLABORATION_INVITATIONS_ENABLED": "true", "COLLABORATION_RECOVERY_ENABLED": "true",
		"INVITATION_SMTP_HOST": "smtp.example.test", "INVITATION_SMTP_FROM": "test@example.test", "INVITATION_PANEL_URL": "https://panel.example.test",
		"INVITATION_DELIVERY_KEYS_JSON": `{"test":"` + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))) + `"}`, "INVITATION_DELIVERY_ACTIVE_KEY_ID": "test",
	} {
		t.Setenv(key, value)
	}
	if _, err := f.mongo.DB.Collection("management_collaboration_migrations").InsertOne(f.mongo.Ctx, bson.M{"_id": "schema", "ready": true, "version": 1}); err != nil {
		t.Fatal(err)
	}
	if err := repositories.EnsureCollaborationIndexes(f.mongo.Ctx, f.mongo.DB); err != nil {
		t.Fatal(err)
	}
}
func (f *ssoHTTPFixture) invitation(t *testing.T, email string) string {
	t.Helper()
	project := primitive.NewObjectID()
	now := time.Now().UTC()
	if _, err := f.mongo.DB.Collection("projects").InsertOne(f.mongo.Ctx, models.Project{ID: project, TenantID: f.tenant, TenantSlug: "company", Slug: "project-" + project.Hex(), Name: "Invited project", IsActive: true}); err != nil {
		t.Fatal(err)
	}
	token, hash, err := utils.GenerateInvitationToken()
	if err != nil {
		t.Fatal(err)
	}
	invitation := models.ManagementInvitation{ID: primitive.NewObjectID(), TenantID: f.tenant, ProjectID: project, NormalizedEmail: email, Role: models.ProjectRoleViewer, Authority: models.CollaborationAuthorityTenant, InvitedBy: f.user, TokenHash: hash, TokenVersion: 1, Status: models.InvitationPending, ExpiresAt: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now}
	if _, err := f.mongo.DB.Collection("management_invitations").InsertOne(f.mongo.Ctx, invitation); err != nil {
		t.Fatal(err)
	}
	return token
}
func (f *ssoHTTPFixture) cookieMode(t *testing.T, client *http.Client, mode string) {
	t.Helper()
	u, _ := url.Parse(f.server.URL)
	cookies := client.Jar.Cookies(u)
	for _, cookie := range cookies {
		remove := mode == "access-only" && cookie.Name == utils.AuthCookieName("tenant", "refresh") || (mode == "refresh-only" || mode == "refresh-fallback") && cookie.Name == utils.AuthCookieName("tenant", "access")
		if remove {
			cookie.MaxAge = -1
			cookie.Path = "/"
			client.Jar.SetCookies(u, []*http.Cookie{cookie})
		}
	}
	if mode == "refresh-fallback" {
		client.Jar.SetCookies(u, []*http.Cookie{{Name: utils.AuthCookieName("tenant", "access"), Value: "expired-or-invalid-access", Path: "/"}})
	}
}
func TestSSOInvitationAccountResolution(t *testing.T) {
	for _, mode := range []string{"access-only", "refresh-only", "refresh-fallback", "both"} {
		t.Run(mode, func(t *testing.T) {
			f := newSSOHTTPFixture(t)
			configureSSOInvitationTest(t, f)
			client := f.client(t)
			response, data := f.call(t, client, "POST", "/api/v1/tenant/auth/sso/complete", `{}`)
			if response.StatusCode != 200 {
				t.Fatalf("complete %d: %s", response.StatusCode, data)
			}
			f.cookieMode(t, client, mode)
			password, _ := bcrypt.GenerateFromPassword([]byte("other-password"), bcrypt.MinCost)
			if _, err := f.mongo.DB.Collection("users").InsertOne(f.mongo.Ctx, bson.M{"_id": primitive.NewObjectID(), "email": "other@example.test", "normalizedEmail": "other@example.test", "password": string(password), "isActive": true}); err != nil {
				t.Fatal(err)
			}
			token := f.invitation(t, "other@example.test")
			response, data = f.call(t, client, "POST", invitationAuthBase+"/exchange", `{"token":"`+token+`"}`)
			if response.StatusCode != 200 || !strings.Contains(string(data), `"stage":"switch_account"`) {
				t.Fatalf("preview did not recognize SSO account %d: %s", response.StatusCode, data)
			}
			response, data = f.call(t, client, "GET", invitationAuthBase+"/continuation", "")
			if response.StatusCode != 200 || !strings.Contains(string(data), `"stage":"switch_account"`) {
				t.Fatalf("resume %d: %s", response.StatusCode, data)
			}
			response, data = f.call(t, client, "POST", invitationAuthBase+"/reauthenticate", `{"email":"other@example.test","password":"other-password"}`)
			if response.StatusCode != 409 || !strings.Contains(string(data), "invitation_account_mismatch") {
				t.Fatalf("reauth did not preserve SSO account %d: %s", response.StatusCode, data)
			}
			// A separate browser proves ownership of the invited account. Transferring
			// its continuation cannot bypass a different signed-in SSO browser account.
			jar, _ := cookiejar.New(nil)
			other := &http.Client{Jar: jar, Timeout: 10 * time.Second}
			response, data = f.call(t, other, "POST", invitationAuthBase+"/exchange", `{"token":"`+token+`"}`)
			if response.StatusCode != 200 {
				t.Fatalf("other exchange %d: %s", response.StatusCode, data)
			}
			response, data = f.call(t, other, "POST", invitationAuthBase+"/reauthenticate", `{"email":"other@example.test","password":"other-password"}`)
			if response.StatusCode != 200 {
				t.Fatalf("other reauth %d: %s", response.StatusCode, data)
			}
			u, _ := url.Parse(f.server.URL)
			client.Jar.SetCookies(u, other.Jar.Cookies(u))
			for _, step := range []struct{ path, body string }{{"verification", `{}`}, {"verify", `{"code":"untrusted-code"}`}, {"accept", `{"mode":"existing"}`}} {
				response, data = f.call(t, client, "POST", invitationAuthBase+"/"+step.path, step.body)
				if response.StatusCode != 409 || !strings.Contains(string(data), "invitation_account_mismatch") {
					t.Fatalf("%s did not preserve SSO account %d: %s", step.path, response.StatusCode, data)
				}
			}
		})
	}
}
func TestSSOInvitationSameAccountJourney(t *testing.T) {
	f := newSSOHTTPFixture(t)
	configureSSOInvitationTest(t, f)
	client := f.client(t)
	response, data := f.call(t, client, "POST", "/api/v1/tenant/auth/sso/complete", `{}`)
	if response.StatusCode != 200 {
		t.Fatalf("complete %d: %s", response.StatusCode, data)
	}
	f.cookieMode(t, client, "access-only")
	token := f.invitation(t, "owner@example.test")
	for _, step := range []struct {
		path, body string
		status     int
	}{
		{"exchange", `{"token":"` + token + `"}`, 200},
		{"reauthenticate", `{"email":"owner@example.test","password":"current-password"}`, 200},
		{"verification", `{}`, 202},
	} {
		response, data = f.call(t, client, "POST", invitationAuthBase+"/"+step.path, step.body)
		if response.StatusCode != step.status {
			t.Fatalf("%s %d: %s", step.path, response.StatusCode, data)
		}
	}
	cfg, keys, err := services.ValidateInvitationConfiguration()
	if err != nil {
		t.Fatal(err)
	}
	captured := &captureCollaborationMail{}
	if ok, err := services.NewInvitationDeliveryWorker(f.mongo.DB, cfg, keys, captured).ProcessNext(f.mongo.Ctx, "sso-http-verification", time.Now()); err != nil || !ok {
		t.Fatalf("verification mail %v %v", ok, err)
	}
	code := strings.TrimPrefix(mailFragment(t, captured.messages[len(captured.messages)-1]), "verification=")
	response, data = f.call(t, client, "POST", invitationAuthBase+"/verify", `{"code":"`+code+`"}`)
	if response.StatusCode != 200 {
		t.Fatalf("verify %d: %s", response.StatusCode, data)
	}
	response, data = f.call(t, client, "POST", invitationAuthBase+"/accept", `{"mode":"existing"}`)
	if response.StatusCode != 200 {
		t.Fatalf("accept %d: %s", response.StatusCode, data)
	}
}
func TestSSOUnlinkClearsOnlyCurrentSSOSessionCookies(t *testing.T) {
	for _, sso := range []bool{true, false} {
		name := "password"
		if sso {
			name = "sso"
		}
		t.Run(name, func(t *testing.T) {
			f := newSSOHTTPFixture(t)
			client := f.client(t)
			response, data := f.call(t, client, "POST", "/api/v1/tenant/auth/sso/complete", `{}`)
			if response.StatusCode != 200 {
				t.Fatalf("complete %d: %s", response.StatusCode, data)
			}
			if !sso {
				tokens, err := utils.GenerateTenantTokens(f.user.Hex(), "owner@example.test", f.tenant.Hex(), "", []string{models.TenantRoleOwner}, "tenant")
				if err != nil {
					t.Fatal(err)
				}
				claims, err := utils.ParseTenantRefreshToken(tokens.RefreshToken)
				if err != nil {
					t.Fatal(err)
				}
				err = services.NewAuthSessionService(repositories.NewAuthSessionRepositoryWithCollection(f.mongo.DB.Collection("auth_sessions"))).Start(f.mongo.Ctx, services.AuthSessionStart{Identity: "management", FamilyID: claims.FamilyID, RefreshTokenID: claims.ID, Scope: claims.Scope, UserID: claims.UserID, TenantID: claims.TenantID, ExpiresAt: time.Unix(tokens.RTExpires, 0)})
				if err != nil {
					t.Fatal(err)
				}
				u, _ := url.Parse(f.server.URL)
				client.Jar.SetCookies(u, []*http.Cookie{{Name: utils.AuthCookieName("tenant", "access"), Value: tokens.AccessToken, Path: "/"}, {Name: utils.AuthCookieName("tenant", "refresh"), Value: tokens.RefreshToken, Path: "/"}})
			}
			response, data = f.call(t, client, "POST", "/api/v1/tenant/auth/sso/unlink", `{"password":"current-password"}`)
			var result struct {
				Data struct {
					SignInRequired bool `json:"signInRequired"`
				}
			}
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != 200 || result.Data.SignInRequired != sso {
				t.Fatalf("unlink %d: %s", response.StatusCode, data)
			}
			cleared := 0
			for _, cookie := range response.Cookies() {
				if cookie.Name == utils.AuthCookieName("tenant", "access") || cookie.Name == utils.AuthCookieName("tenant", "refresh") {
					if cookie.MaxAge >= 0 || cookie.Value != "" {
						t.Fatal("returned live cookie on unlink")
					}
					cleared++
				}
			}
			if sso && cleared != 2 || !sso && cleared != 0 {
				t.Fatalf("cleared %d cookies for SSO=%v", cleared, sso)
			}
			response, data = f.call(t, client, "GET", "/api/v1/tenant/auth/session", "")
			if response.StatusCode != 200 || strings.Contains(string(data), `"authenticated":true`) == sso {
				t.Fatalf("post-unlink session %d: %s", response.StatusCode, data)
			}
		})
	}
}
func TestSSOCallbackFailureClearsBothContinuationCookies(t *testing.T) {
	f := newSSOHTTPFixture(t)
	client := f.client(t)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, data := f.call(t, client, "GET", "/api/v1/tenant/auth/sso/callback?state=invalid&error=access_denied", "")
	if response.StatusCode != 303 || response.Header.Get("Location") != "https://panel.example.test/auth/sso/callback?result=failed" {
		t.Fatalf("callback %d: %s", response.StatusCode, data)
	}
	cleared := map[string]bool{}
	for _, cookie := range response.Cookies() {
		if cookie.MaxAge < 0 && cookie.Value == "" {
			cleared[cookie.Name] = true
		}
	}
	if !cleared[utils.SSOCookieName("browser")] || !cleared[utils.SSOCookieName("completion")] {
		t.Fatalf("cookies not cleared: %v", cleared)
	}
}
