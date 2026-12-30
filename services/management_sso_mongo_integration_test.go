//go:build integration

package services

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/internal/testoidc"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestSSOMongoLinkedLoginAndRevocation(t *testing.T) {
	f := testmongo.New(t)
	fake := testoidc.New(t)
	t.Setenv("MANAGEMENT_MFA_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32))))
	t.Setenv("TENANT_JWT_SECRET", strings.Repeat("test-jwt-", 6))
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("s", 32)))
	service := NewManagementSSOService(f.DB, SSOSettings{EncryptionKey: key, CallbackURL: "https://api.example.test/api/v1/tenant/auth/sso/callback", PanelURL: "https://panel.example.test/auth/sso/callback", AllowedHosts: []string{"idp.example.test"}})
	service.httpClientFactory = func(ssoEndpointPolicy) (*http.Client, func()) { return fake.Client, func() {} }
	user, tenant, other := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	insert := func(collection string, value any) {
		t.Helper()
		if _, err := f.DB.Collection(collection).InsertOne(f.Ctx, value); err != nil {
			t.Fatal(err)
		}
	}
	insert("users", models.User{ID: user, Email: "owner@example.test", IsActive: true})
	insert("tenants", models.Tenant{ID: tenant, Slug: "company", IsActive: true})
	insert("tenants", models.Tenant{ID: other, Slug: "other", IsActive: true})
	for _, id := range []primitive.ObjectID{tenant, other} {
		insert("tenant_memberships", models.TenantMembership{ID: primitive.NewObjectID(), TenantID: id, UserID: user, Roles: []string{models.TenantRoleOwner}, Status: models.MembershipStatusActive})
	}
	if err := repositories.EnsureManagementSSOIndexes(f.Ctx, f.DB); err != nil {
		t.Fatal(err)
	}
	sessions := repositories.NewAuthSessionRepositoryWithCollection(f.DB.Collection("auth_sessions"))
	if err := sessions.EnsureIndexes(f.Ctx); err != nil {
		t.Fatal(err)
	}
	config, err := service.SaveConfig(f.Ctx, user, tenant, SSOConfigInput{Issuer: testoidc.Issuer, ClientID: "client", ClientSecret: "secret", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if config.Secret == "secret" {
		t.Fatal("plaintext client secret")
	}
	var captured models.ManagementPrincipal
	issue := func(ctx context.Context, u *models.User, ten models.Tenant, roles []string, e models.ManagementAuthEvidence) error {
		tokens, err := utils.GenerateTenantTokens(u.ID.Hex(), u.Email, ten.ID.Hex(), "", roles, "tenant", e)
		if err != nil {
			return err
		}
		c, err := utils.ParseTenantRefreshToken(tokens.RefreshToken)
		if err != nil {
			return err
		}
		captured = models.ManagementPrincipal{ManagementAuthEvidence: c.ManagementAuthEvidence, UserID: c.UserID, TenantID: c.TenantID, Scope: c.Scope, FamilyID: c.FamilyID}
		return NewAuthSessionService(sessions).Start(ctx, AuthSessionStart{ManagementAuthEvidence: e, Identity: "management", FamilyID: c.FamilyID, RefreshTokenID: c.ID, Scope: c.Scope, UserID: c.UserID, TenantID: c.TenantID, ExpiresAt: time.Unix(tokens.RTExpires, 0)})
	}
	if err := issue(f.Ctx, &models.User{ID: user, Email: "owner@example.test"}, models.Tenant{ID: tenant}, []string{models.TenantRoleOwner}, models.ManagementAuthEvidence{}); err != nil {
		t.Fatal(err)
	}
	passwordPrincipal := captured
	callback := func(start SSOStartResult, claims map[string]any) (string, error) {
		t.Helper()
		u, _ := url.Parse(start.AuthorizationURL)
		return service.Callback(f.Ctx, u.Query().Get("state"), start.Browser, fake.Code(t, start.AuthorizationURL, claims))
	}
	// An IdP-provided email, including the existing owner's email, never links an account.
	unlinked, err := service.Start(f.Ctx, "company", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callback(unlinked, map[string]any{"email": "owner@example.test", "email_verified": true}); !errors.Is(err, ErrSSONotLinked) {
		t.Fatalf("email auto-link: %v", err)
	}
	link, err := service.Start(f.Ctx, "company", &passwordPrincipal, 0)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link.AuthorizationURL)
	code := fake.Code(t, link.AuthorizationURL, nil)
	if _, err := service.Callback(f.Ctx, u.Query().Get("state"), strings.Repeat("x", 43), code); !errors.Is(err, ErrSSOInvalid) {
		t.Fatalf("browser mismatch: %v", err)
	}
	linkedTicket, err := service.Callback(f.Ctx, u.Query().Get("state"), link.Browser, code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Callback(f.Ctx, u.Query().Get("state"), link.Browser, code); !errors.Is(err, ErrSSOInvalid) {
		t.Fatalf("state replay: %v", err)
	}
	result, err := service.Complete(f.Ctx, linkedTicket, link.Browser, "", nil)
	if err != nil || !result.Linked {
		t.Fatalf("link completion: %+v %v", result, err)
	}
	login := func() (string, string) {
		t.Helper()
		start, err := service.Start(f.Ctx, "company", nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ticket, err := callback(start, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ticket, start.Browser
	}
	ticket, browser := login()
	result, err = service.Complete(f.Ctx, ticket, browser, "", issue)
	if err != nil || result.Linked || result.User.ID != user || len(result.AllTenants) != 1 || result.AllTenants[0].ID != tenant {
		t.Fatalf("login: %+v %v", result, err)
	}
	if err := sessions.ValidateManagementFamily(f.Ctx, captured, time.Now()); err != nil {
		t.Fatal(err)
	}
	ssoPrincipal := captured
	ssoPrincipal.TenantID = other.Hex()
	if err := sessions.ValidateManagementFamily(f.Ctx, ssoPrincipal, time.Now()); !errors.Is(err, repositories.ErrManagementSessionInvalid) {
		t.Fatalf("cross tenant: %v", err)
	}
	if _, err := service.Complete(f.Ctx, ticket, browser, "", issue); !errors.Is(err, ErrSSOInvalid) {
		t.Fatalf("completion replay: %v", err)
	}
	// Concurrent completions create exactly one session (transaction retries are internal).
	ticket, browser = login()
	var winners atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := service.Complete(f.Ctx, ticket, browser, "", func(context.Context, *models.User, models.Tenant, []string, models.ManagementAuthEvidence) error {
				winners.Add(1)
				return nil
			})
			if err != nil && !errors.Is(err, ErrSSOInvalid) {
				t.Errorf("concurrent completion: %v", err)
			}
		}()
	}
	wg.Wait()
	// An issuer callback can be retried by Mongo, but only one committed consume succeeds.
	if winners.Load() != 1 {
		t.Fatalf("completion issuers: %d", winners.Load())
	}
	staleTicket, staleBrowser := login()
	if err := service.Unlink(f.Ctx, user, tenant, models.ManagementAuthEvidence{}, 0); err != nil {
		t.Fatal(err)
	}
	if err := sessions.ValidateManagementFamily(f.Ctx, captured, time.Now()); !errors.Is(err, repositories.ErrManagementSessionInvalid) {
		t.Fatalf("unlinked session: %v", err)
	}
	if _, err := service.Complete(f.Ctx, staleTicket, staleBrowser, "", issue); !errors.Is(err, ErrSSOInvalid) {
		t.Fatalf("unlinked pending login: %v", err)
	}
	// Connection generations revoke both in-flight callbacks and existing linked sessions.
	link, err = service.Start(f.Ctx, "company", &passwordPrincipal, 0)
	if err != nil {
		t.Fatal(err)
	}
	linkedTicket, err = callback(link, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Complete(f.Ctx, linkedTicket, link.Browser, "", nil); err != nil {
		t.Fatal(err)
	}
	ticket, browser = login()
	if _, err := service.Complete(f.Ctx, ticket, browser, "", issue); err != nil {
		t.Fatal(err)
	}
	pending, err := service.Start(f.Ctx, "company", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	config, err = service.SaveConfig(f.Ctx, user, tenant, SSOConfigInput{Issuer: testoidc.Issuer, ClientID: "client", Enabled: false, Version: config.Version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callback(pending, nil); !errors.Is(err, ErrSSOInvalid) {
		t.Fatalf("disabled callback: %v", err)
	}
	if err := sessions.ValidateManagementFamily(f.Ctx, captured, time.Now()); !errors.Is(err, repositories.ErrManagementSessionInvalid) {
		t.Fatalf("disabled session: %v", err)
	}
	if _, err := service.Start(f.Ctx, "company", nil, 0); !errors.Is(err, ErrSSOUnavailable) {
		t.Fatalf("disabled start: %v", err)
	}
	// An enrolled local factor is required even after successful company authentication.
	config, err = service.SaveConfig(f.Ctx, user, tenant, SSOConfigInput{Issuer: testoidc.Issuer, ClientID: "client", Enabled: true, Version: config.Version})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := utils.EncryptMFASecret("JBSWY3DPEHPK3PXP", ssoMFAKey(), user.Hex())
	if err != nil {
		t.Fatal(err)
	}
	codes, hashes, err := utils.GenerateMFARecoveryCodes(user.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.Collection("users").UpdateOne(f.Ctx, bson.M{"_id": user}, bson.M{"$set": bson.M{"mfa": models.ManagementMFAState{Enabled: true, Version: 1, RecoveryHashes: hashes, Secret: secret}}}); err != nil {
		t.Fatal(err)
	}
	ticket, browser = login()
	if _, err := service.Complete(f.Ctx, ticket, browser, "", issue); !errors.Is(err, ErrMFARequired) {
		t.Fatalf("MFA bypass: %v", err)
	}
	if _, err := service.Complete(f.Ctx, ticket, browser, codes[0], issue); err != nil {
		t.Fatal(err)
	}
	ticket, browser = login()
	if _, err := service.Complete(f.Ctx, ticket, browser, codes[0], issue); !errors.Is(err, utils.ErrInvalidMFACode) {
		t.Fatalf("recovery replay: %v", err)
	}
	if _, err := f.DB.Collection("tenant_memberships").UpdateOne(f.Ctx, bson.M{"tenantId": tenant, "userId": user}, bson.M{"$set": bson.M{"status": models.MembershipStatusDisabled}}); err != nil {
		t.Fatal(err)
	}
	if err := sessions.ValidateManagementFamily(f.Ctx, captured, time.Now()); !errors.Is(err, repositories.ErrManagementSessionInvalid) {
		t.Fatalf("removed member session: %v", err)
	}
}
