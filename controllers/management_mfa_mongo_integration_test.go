//go:build integration

package controllers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"github.com/pquerna/otp/totp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/event"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"golang.org/x/crypto/bcrypt"
)

func TestMFAHTTPMutationKeepsRecoveryScreenSessionUsable(t *testing.T) {
	f := testmongo.New(t)
	defer OverrideCollaborationDatabase(f.DB)()
	t.Setenv("TENANT_JWT_SECRET", strings.Repeat("test-jwt-key-", 4))
	t.Setenv("MANAGEMENT_MFA_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32))))
	id, tenant := primitive.NewObjectID(), primitive.NewObjectID()
	hash, _ := bcrypt.GenerateFromPassword([]byte("current-password"), bcrypt.MinCost)
	if _, err := f.DB.Collection("users").InsertOne(f.Ctx, bson.M{"_id": id, "email": "owner@example.test", "normalizedEmail": "owner@example.test", "password": string(hash), "isActive": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.Collection("tenants").InsertOne(f.Ctx, models.Tenant{ID: tenant, Slug: "company", Plan: models.PlanPro, IsActive: true}); err != nil {
		t.Fatal(err)
	}
	repo := repositories.NewAuthSessionRepositoryWithCollection(f.DB.Collection("auth_sessions"))
	t.Cleanup(middlewares.OverrideManagementSessionValidator(func(ctx context.Context, p models.ManagementPrincipal) error {
		return repo.ValidateManagementFamily(ctx, p, time.Now())
	}))
	tokens, err := utils.GenerateTenantTokens(id.Hex(), "owner@example.test", tenant.Hex(), "", []string{models.TenantRoleOwner}, string(models.RoleScopeTenant))
	if err != nil {
		t.Fatal(err)
	}
	if err := startManagementSessionInDatabase(f.Ctx, f.DB, tokens); err != nil {
		t.Fatal(err)
	}
	app := fiber.New()
	app.Use(middlewares.ManagementAuthenticate)
	app.Post("/enroll", BeginManagementMFA)
	app.Post("/confirm", ConfirmManagementMFA)
	app.Post("/disable", DisableManagementMFA)
	app.Get("/status", ManagementMFAStatus)
	call := func(method, path, token string, body any) (*http.Response, []byte) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := app.Test(req, 10000)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, data
	}
	resp, data := call("POST", "/enroll", tokens.AccessToken, bson.M{"password": "current-password"})
	if resp.StatusCode != 200 {
		t.Fatalf("enroll %d: %s", resp.StatusCode, data)
	}
	var enrollment struct {
		Data services.MFAEnrollment `json:"data"`
	}
	if err := json.Unmarshal(data, &enrollment); err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(enrollment.Data.Secret, time.Now())
	resp, data = call("POST", "/confirm", tokens.AccessToken, bson.M{"enrollmentId": enrollment.Data.ID, "code": code})
	if resp.StatusCode != 200 {
		t.Fatalf("confirm %d: %s", resp.StatusCode, data)
	}
	var result struct {
		Data struct {
			RecoveryCodes  []string `json:"recoveryCodes"`
			SignInRequired bool     `json:"signInRequired"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if result.Data.SignInRequired || len(result.Data.RecoveryCodes) != 10 {
		t.Fatalf("recovery screen would lose session: %s", data)
	}
	var freshAccess string
	for _, cookie := range resp.Cookies() {
		if cookie.Name == utils.AuthCookieName(utils.TokenScopeTenant, "access") {
			freshAccess = cookie.Value
		}
	}
	if freshAccess == "" {
		t.Fatal("new session cookie missing")
	}
	resp, data = call("GET", "/status", freshAccess, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("background status lost recovery screen: %d %s", resp.StatusCode, data)
	}
	resp, _ = call("GET", "/status", tokens.AccessToken, nil)
	if resp.StatusCode != 401 {
		t.Fatal("pre-enrollment access session survived")
	}
	oldClaims, _ := utils.ParseTenantRefreshToken(tokens.RefreshToken)
	if err := services.NewAuthSessionService(repo).RotateManagement(f.Ctx, oldClaims.FamilyID, oldClaims.ID, "next", time.Now().Add(time.Hour)); !errors.Is(err, services.ErrRefreshReuse) {
		t.Fatalf("pre-enrollment refresh session survived: %v", err)
	}
	resp, data = call("POST", "/disable", freshAccess, bson.M{"password": "current-password", "code": result.Data.RecoveryCodes[0]})
	if resp.StatusCode != 200 {
		t.Fatalf("disable %d %s", resp.StatusCode, data)
	}
	resp, _ = call("GET", "/status", freshAccess, nil)
	if resp.StatusCode != 401 {
		t.Fatal("pre-disable session survived")
	}
}

func TestMFAHTTPRenewalUsesCommittedGenerationAfterConcurrentChange(t *testing.T) {
	for _, operation := range []string{"disable", "recovery-codes"} {
		t.Run(operation, func(t *testing.T) {
			f := testmongo.New(t)
			key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32)))
			t.Setenv("MANAGEMENT_MFA_ENCRYPTION_KEY", key)
			t.Setenv("TENANT_JWT_SECRET", strings.Repeat("test-jwt-key-", 4))
			id, tenant := primitive.NewObjectID(), primitive.NewObjectID()
			passwordHash, _ := bcrypt.GenerateFromPassword([]byte("current-password"), bcrypt.MinCost)
			if _, err := f.DB.Collection("users").InsertOne(f.Ctx, bson.M{"_id": id, "email": "owner@example.test", "password": string(passwordHash), "isActive": true}); err != nil {
				t.Fatal(err)
			}
			svc := services.NewManagementMFAService(repositories.NewManagementMFARepository(f.DB), key)
			enrollment, err := svc.Begin(f.Ctx, id, "owner@example.test")
			if err != nil {
				t.Fatal(err)
			}
			code, _ := totp.GenerateCode(enrollment.Secret, time.Now())
			codes, err := svc.Confirm(f.Ctx, id, enrollment.ID, code)
			if err != nil {
				t.Fatal(err)
			}
			tokens, err := utils.GenerateTenantTokens(id.Hex(), "owner@example.test", tenant.Hex(), "", []string{models.TenantRoleOwner}, string(models.RoleScopeTenant), models.ManagementAuthEvidence{MFAVersion: 1, MFAVerified: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := startManagementSessionInDatabase(f.Ctx, f.DB, tokens); err != nil {
				t.Fatal(err)
			}
			var armed atomic.Bool
			concurrentResult := make(chan error, 1)
			monitor := &event.CommandMonitor{Succeeded: func(ctx context.Context, e *event.CommandSucceededEvent) {
				if e.CommandName != "find" {
					return
				}
				ns := e.Reply.Lookup("cursor", "ns")
				if ns.Type != bson.TypeString || ns.StringValue() != f.DB.Name()+".users" || !armed.CompareAndSwap(true, false) {
					return
				}
				// The server has returned the controller's version-1 account read.
				// A separate client commits version 2 before that read is decoded.
				_, err := svc.RegenerateRecoveryCodes(ctx, id, codes.RecoveryCodes[0])
				concurrentResult <- err
			}}
			client, err := mongo.Connect(f.Ctx, options.Client().ApplyURI(os.Getenv("AUTOTABLE_COLLABORATION_MONGO_URI")).SetMonitor(monitor))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
			defer OverrideCollaborationDatabase(client.Database(f.DB.Name()))()
			repo := repositories.NewAuthSessionRepositoryWithCollection(f.DB.Collection("auth_sessions"))
			t.Cleanup(middlewares.OverrideManagementSessionValidator(func(ctx context.Context, p models.ManagementPrincipal) error {
				return repo.ValidateManagementFamily(ctx, p, time.Now())
			}))
			app := fiber.New()
			app.Use(middlewares.ManagementAuthenticate)
			if operation == "disable" {
				app.Post("/change", DisableManagementMFA)
			} else {
				app.Post("/change", RegenerateManagementMFARecovery)
			}
			code, _ = totp.GenerateCode(enrollment.Secret, time.Now().Add(30*time.Second))
			body, _ := json.Marshal(bson.M{"password": "current-password", "code": code})
			req := httptest.NewRequest("POST", "/change", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
			armed.Store(true)
			resp, err := app.Test(req, 10000)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			select {
			case err := <-concurrentResult:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("concurrent factor change was not injected")
			}
			var result struct {
				Data struct {
					SignInRequired bool `json:"signInRequired"`
				} `json:"data"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != 200 || result.Data.SignInRequired {
				t.Fatalf("committed mutation did not retain browser session: status=%d signInRequired=%v", resp.StatusCode, result.Data.SignInRequired)
			}
			var access string
			for _, cookie := range resp.Cookies() {
				if cookie.Name == utils.AuthCookieName(utils.TokenScopeTenant, "access") {
					access = cookie.Value
				}
			}
			claims, err := utils.ParseTenantToken(access)
			if err != nil {
				t.Fatal(err)
			}
			if claims.MFAVersion != 3 || claims.MFAVerified != (operation != "disable") {
				t.Fatalf("renewal used wrong evidence: version=%d verified=%v", claims.MFAVersion, claims.MFAVerified)
			}
			if err := repo.ValidateManagementFamily(f.Ctx, models.ManagementPrincipal{UserID: id.Hex(), TenantID: tenant.Hex(), Scope: "tenant", FamilyID: claims.FamilyID}, time.Now()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
