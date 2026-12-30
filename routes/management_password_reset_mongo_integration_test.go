//go:build integration

package routes

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
)

const resetPath = "/api/v1/tenant/auth/password-reset"

type resetMailbox struct {
	failures int
	messages []models.InvitationMessage
}

func (m *resetMailbox) Send(_ context.Context, message models.InvitationMessage) error {
	if m.failures > 0 {
		m.failures--
		return errors.New("SMTP connection failed")
	}
	m.messages = append(m.messages, message)
	return nil
}

type resetFixture struct {
	*ssoHTTPFixture
	service *services.ManagementPasswordResetService
	mail    *resetMailbox
}

func newResetFixture(t *testing.T) *resetFixture {
	t.Helper()
	f := &resetFixture{ssoHTTPFixture: newSSOHTTPFixture(t), mail: &resetMailbox{}}
	for key, value := range map[string]string{
		"PASSWORD_RESET_ENABLED": "true",
		"INVITATION_SMTP_HOST":   "smtp.example.test", "INVITATION_SMTP_PORT": "2587", "INVITATION_SMTP_TLS_MODE": "starttls",
		"INVITATION_SMTP_FROM": "noreply@example.test", "INVITATION_SMTP_USERNAME": "", "INVITATION_SMTP_PASSWORD": "",
		"INVITATION_PANEL_URL":              "https://panel.example.test",
		"INVITATION_DELIVERY_KEYS_JSON":     `{"test":"` + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))) + `"}`,
		"INVITATION_DELIVERY_ACTIVE_KEY_ID": "test",
	} {
		t.Setenv(key, value)
	}
	cfg, keys, err := services.ValidateInvitationConfiguration()
	if err != nil {
		t.Fatal(err)
	}
	if err := repositories.NewManagementPasswordResetRepository(f.mongo.DB).EnsureIndexes(f.mongo.Ctx); err != nil {
		t.Fatal(err)
	}
	f.service = services.NewManagementPasswordResetService(f.mongo.DB, cfg, keys)
	return f
}

func (f *resetFixture) browser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, Timeout: 10 * time.Second}
}

func (f *resetFixture) expect(t *testing.T, client *http.Client, method, path, body string, status int) string {
	t.Helper()
	response, data := f.call(t, client, method, path, body)
	if response.StatusCode != status {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, response.StatusCode, status, data)
	}
	return string(data)
}

func (f *resetFixture) deliver(t *testing.T) {
	t.Helper()
	for {
		found, err := f.service.DeliverNext(f.mongo.Ctx, "test", f.mail)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return
		}
	}
}

func (f *resetFixture) set(t *testing.T, fields bson.M) {
	t.Helper()
	if _, err := f.mongo.DB.Collection("management_password_resets").UpdateOne(f.mongo.Ctx, bson.M{"_id": f.user}, bson.M{"$set": fields}); err != nil {
		t.Fatal(err)
	}
}

var resetLink = regexp.MustCompile(`https://panel\.example\.test/reset-password#([\w-]+)`)

// link requests a reset over HTTP and returns the token from the email.
func (f *resetFixture) link(t *testing.T) string {
	t.Helper()
	before := len(f.mail.messages)
	f.expect(t, f.browser(), "POST", resetPath+"/request", `{"email":" OWNER@example.test "}`, 202)
	f.deliver(t)
	if len(f.mail.messages) != before+1 {
		t.Fatalf("%d emails sent, want 1", len(f.mail.messages)-before)
	}
	message := f.mail.messages[before]
	match := resetLink.FindStringSubmatch(message.TextBody)
	if match == nil || message.To != "owner@example.test" {
		t.Fatal("email has no reset link or a wrong recipient")
	}
	return match[1]
}

func completeBody(token, password string) string {
	return fmt.Sprintf(`{"token":%q,"password":%q}`, token, password)
}

func loginBody(password string) string {
	return fmt.Sprintf(`{"email":"owner@example.test","password":%q}`, password)
}

func TestCollaborationPasswordResetReplacesPasswordAndSignsOutEveryDevice(t *testing.T) {
	f := newResetFixture(t)
	device := f.browser()
	f.expect(t, device, "POST", "/api/v1/tenant/auth/login", loginBody("current-password"), 200)
	f.expect(t, device, "GET", "/api/v1/tenant/auth/me", "", 200)
	application := bson.M{"familyId": "app", "sessionKey": "app", "identity": "application", "userId": f.user.Hex(), "expiresAt": time.Now().Add(time.Hour)}
	if _, err := f.mongo.DB.Collection("auth_sessions").InsertOne(f.mongo.Ctx, application); err != nil {
		t.Fatal(err)
	}

	token := f.link(t)
	stored, err := f.mongo.DB.Collection("management_password_resets").FindOne(f.mongo.Ctx, bson.M{"_id": f.user}).Raw()
	if err != nil || strings.Contains(stored.String(), token) {
		t.Fatalf("reset secret stored in the database (error %v)", err)
	}
	f.expect(t, f.browser(), "POST", resetPath+"/complete", completeBody(token, "short"), 400)
	f.expect(t, f.browser(), "POST", resetPath+"/complete", completeBody(token, "brand-new-password"), 200)

	f.expect(t, device, "GET", "/api/v1/tenant/auth/me", "", 401)
	f.expect(t, device, "POST", "/api/v1/tenant/auth/refresh", "", 401)
	f.expect(t, f.browser(), "POST", "/api/v1/tenant/auth/login", loginBody("current-password"), 401)
	fresh := f.browser()
	f.expect(t, fresh, "POST", "/api/v1/tenant/auth/login", loginBody("brand-new-password"), 200)
	f.expect(t, fresh, "GET", "/api/v1/tenant/auth/me", "", 200)
	f.expect(t, f.browser(), "POST", resetPath+"/complete", completeBody(token, "another-password"), 410)
	if count, err := f.mongo.DB.Collection("auth_sessions").CountDocuments(f.mongo.Ctx, bson.M{"identity": "application", "revokedAt": bson.M{"$exists": false}}); err != nil || count != 1 {
		t.Fatalf("application session changed: %d %v", count, err)
	}

	// A sign-in that checked the old password before the reset cannot finish.
	late := models.AuthSession{FamilyID: "late", Identity: "management", Scope: "tenant", UserID: f.user.Hex(), TenantID: f.tenant.Hex(), ExpiresAt: time.Now().Add(time.Hour)}
	if err := repositories.NewAuthSessionRepositoryWithCollection(f.mongo.DB.Collection("auth_sessions")).Create(f.mongo.Ctx, late); !errors.Is(err, repositories.ErrManagementSessionInvalid) {
		t.Fatalf("old sign-in created a session: %v", err)
	}
	f.deliver(t)
	notice := f.mail.messages[len(f.mail.messages)-1]
	if notice.Subject != "Your AutoTable password was changed" || resetLink.MatchString(notice.TextBody) {
		t.Fatalf("unexpected confirmation %q", notice.Subject)
	}
}

func TestCollaborationPasswordResetKeepsTwoFactorAuthentication(t *testing.T) {
	f := newResetFixture(t)
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32)))
	t.Setenv("MANAGEMENT_MFA_ENCRYPTION_KEY", key)
	secret, err := utils.EncryptMFASecret("JBSWY3DPEHPK3PXP", key, f.user.Hex())
	if err != nil {
		t.Fatal(err)
	}
	codes, hashes, err := utils.GenerateMFARecoveryCodes(f.user.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.mongo.DB.Collection("users").UpdateOne(f.mongo.Ctx, bson.M{"_id": f.user}, bson.M{"$set": bson.M{"mfa": models.ManagementMFAState{Enabled: true, Version: 1, Secret: secret, RecoveryHashes: hashes}}}); err != nil {
		t.Fatal(err)
	}
	f.expect(t, f.browser(), "POST", resetPath+"/complete", completeBody(f.link(t), "brand-new-password"), 200)
	if body := f.expect(t, f.browser(), "POST", "/api/v1/tenant/auth/login", loginBody("brand-new-password"), 401); !strings.Contains(body, "mfa_required") {
		t.Fatalf("second factor not requested: %s", body)
	}
	device := f.browser()
	f.expect(t, device, "POST", "/api/v1/tenant/auth/login", fmt.Sprintf(`{"email":"owner@example.test","password":"brand-new-password","mfaCode":%q}`, codes[0]), 200)
	f.expect(t, device, "GET", "/api/v1/tenant/auth/me", "", 200)
}

func TestCollaborationPasswordResetHidesAccountsAndLimitsEmail(t *testing.T) {
	f := newResetFixture(t)
	known := f.expect(t, f.browser(), "POST", resetPath+"/request", `{"email":"owner@example.test"}`, 202)
	for _, email := range []string{"nobody@example.test", "not-an-address", ".*@example.test"} {
		if got := f.expect(t, f.browser(), "POST", resetPath+"/request", fmt.Sprintf(`{"email":%q}`, email), 202); got != known {
			t.Fatalf("response for %q differs: %s", email, got)
		}
	}
	f.expect(t, f.browser(), "POST", resetPath+"/request", `{"email":"owner@example.test"}`, 202)
	f.deliver(t)
	if len(f.mail.messages) != 1 {
		t.Fatalf("%d emails inside the cooldown, want 1", len(f.mail.messages))
	}
	for i := 0; i < 8; i++ {
		f.set(t, bson.M{"requestedAt": time.Now().Add(-2 * time.Minute)})
		if err := f.service.Request(f.mongo.Ctx, "owner@example.test"); err != nil {
			t.Fatal(err)
		}
		f.deliver(t)
	}
	if len(f.mail.messages) != 5 {
		t.Fatalf("%d emails in one hour, want 5", len(f.mail.messages))
	}
	f.set(t, bson.M{"requestedAt": time.Now().Add(-2 * time.Hour), "windowStartedAt": time.Now().Add(-2 * time.Hour)})
	f.link(t)

	if _, err := f.mongo.DB.Collection("users").UpdateOne(f.mongo.Ctx, bson.M{"_id": f.user}, bson.M{"$set": bson.M{"isActive": false}}); err != nil {
		t.Fatal(err)
	}
	f.set(t, bson.M{"requestedAt": time.Now().Add(-2 * time.Hour)})
	sent := len(f.mail.messages)
	f.expect(t, f.browser(), "POST", resetPath+"/request", `{"email":"owner@example.test"}`, 202)
	f.deliver(t)
	if len(f.mail.messages) != sent {
		t.Fatal("disabled account received a reset link")
	}
}

func TestCollaborationPasswordResetRejectsStaleLinks(t *testing.T) {
	f := newResetFixture(t)
	reject := func(name, token string) {
		t.Helper()
		if err := f.service.Complete(f.mongo.Ctx, token, []byte("brand-new-password")); !errors.Is(err, repositories.ErrPasswordResetInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	reject("unknown", "unknown-token")
	first := f.link(t)
	f.set(t, bson.M{"requestedAt": time.Now().Add(-2 * time.Minute)})
	second := f.link(t)
	reject("replaced", first)
	f.set(t, bson.M{"expiresAt": time.Now().Add(-time.Second)})
	reject("expired", second)
	f.set(t, bson.M{"expiresAt": time.Now().Add(time.Minute)})
	if _, err := f.mongo.DB.Collection("users").UpdateOne(f.mongo.Ctx, bson.M{"_id": f.user}, bson.M{"$set": bson.M{"email": "moved@example.test", "normalizedEmail": "moved@example.test"}}); err != nil {
		t.Fatal(err)
	}
	reject("changed address", second)
	f.expect(t, f.browser(), "POST", "/api/v1/tenant/auth/login", `{"email":"moved@example.test","password":"current-password"}`, 200)
}

func TestCollaborationPasswordResetLinkWorksOnceConcurrently(t *testing.T) {
	f := newResetFixture(t)
	token := f.link(t)
	results := make([]error, 6)
	var wait sync.WaitGroup
	for i := range results {
		wait.Add(1)
		go func() {
			defer wait.Done()
			results[i] = f.service.Complete(f.mongo.Ctx, token, []byte(fmt.Sprintf("new-password-%d", i)))
		}()
	}
	wait.Wait()
	succeeded := 0
	for _, err := range results {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, repositories.ErrPasswordResetInvalid) {
			t.Errorf("unexpected failure: %v", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("link worked %d times", succeeded)
	}
}

func TestCollaborationPasswordResetRetriesEmailAndRemovesContent(t *testing.T) {
	f := newResetFixture(t)
	f.mail.failures = 1
	f.expect(t, f.browser(), "POST", resetPath+"/request", `{"email":"owner@example.test"}`, 202)
	f.deliver(t)
	if len(f.mail.messages) != 0 {
		t.Fatal("failed email reported as sent")
	}
	f.set(t, bson.M{"nextAttemptAt": time.Now().Add(-time.Second)})
	f.deliver(t)
	if len(f.mail.messages) != 1 {
		t.Fatal("failed email was not retried")
	}
	var stored models.ManagementPasswordReset
	if err := f.mongo.DB.Collection("management_password_resets").FindOne(f.mongo.Ctx, bson.M{"_id": f.user}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.MailStatus != "sent" || stored.EncryptedPayload != "" {
		t.Fatalf("delivered email kept: %s", stored.MailStatus)
	}
}
