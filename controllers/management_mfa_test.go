package controllers

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
	"golang.org/x/crypto/bcrypt"
)

func TestMFALoginRequiresFactorBeforeMembershipsOrCookies(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("password is insufficient", func(mt *mtest.T) {
		previous := collaborationDatabase
		collaborationDatabase = func() *mongo.Database { return mt.DB }
		defer func() { collaborationDatabase = previous }()
		id := primitive.NewObjectID()
		hash, _ := bcrypt.GenerateFromPassword([]byte("correct-password"), bcrypt.MinCost)
		account := bson.D{{Key: "_id", Value: id}, {Key: "email", Value: "owner@example.test"}, {Key: "password", Value: string(hash)}, {Key: "isActive", Value: true}, {Key: "mfa", Value: bson.M{"version": int64(1), "enabled": true}}}
		mt.AddMockResponses(mtest.CreateCursorResponse(0, mt.DB.Name()+".users", mtest.FirstBatch, account), mtest.CreateCursorResponse(0, mt.DB.Name()+".users", mtest.FirstBatch, account))
		app := fiber.New()
		app.Post("/", TenantLogin)
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"email":"owner@example.test","password":"correct-password"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			mt.Fatal(err)
		}
		defer resp.Body.Close()
		var result struct {
			Data struct {
				Code string `json:"code"`
			} `json:"data"`
		}
		json.NewDecoder(resp.Body).Decode(&result)
		if resp.StatusCode != 401 || result.Data.Code != "mfa_required" || len(resp.Cookies()) != 0 || resp.Header.Get("Cache-Control") != "no-store" {
			mt.Fatalf("factor bypass/status/cookies = %d,%s,%v", resp.StatusCode, result.Data.Code, resp.Cookies())
		}
		for _, event := range mt.GetAllStartedEvents() {
			if event.CommandName != "find" || event.Command.Lookup("find").StringValue() != "users" {
				mt.Fatal("issued session or fetched memberships before factor")
			}
		}
	})
}

func TestMFARoutesRejectMissingPrincipal(t *testing.T) {
	for _, handler := range []fiber.Handler{ManagementMFAStatus, BeginManagementMFA, ConfirmManagementMFA, DisableManagementMFA, RegenerateManagementMFARecovery} {
		app := fiber.New()
		app.Post("/", handler)
		resp, err := app.Test(httptest.NewRequest("POST", "/", strings.NewReader(`{}`)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("missing principal = %d", resp.StatusCode)
		}
	}
}

func TestMFAErrorsDoNotIssueCredentialsOrLeakDetails(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{{services.ErrMFARequired, 401, "mfa_required"}, {services.ErrMFARateLimited, 429, "mfa_rate_limited"}, {services.ErrMFAEnrollmentExpired, 410, "mfa_enrollment_expired"}} {
		app := fiber.New()
		app.Post("/", func(c *fiber.Ctx) error { return managementMFAError(c, tc.err) })
		resp, err := app.Test(httptest.NewRequest("POST", "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Data struct {
				Code string `json:"code"`
			} `json:"data"`
		}
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != tc.status || out.Data.Code != tc.code || len(resp.Cookies()) != 0 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("MFA error = %d,%+v", resp.StatusCode, out)
		}
	}
}
