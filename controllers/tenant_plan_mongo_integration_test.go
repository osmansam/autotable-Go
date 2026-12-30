//go:build integration

package controllers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"golang.org/x/crypto/bcrypt"
)

func TestTenantPlanMongoGatesMFAEnrollment(t *testing.T) {
	f := testmongo.New(t)
	defer OverrideCollaborationDatabase(f.DB)()
	t.Setenv("TENANT_JWT_SECRET", strings.Repeat("test-jwt-key-", 4))
	t.Setenv("MANAGEMENT_MFA_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32))))
	id, tenant := primitive.NewObjectID(), primitive.NewObjectID()
	hash, _ := bcrypt.GenerateFromPassword([]byte("current-password"), bcrypt.MinCost)
	if _, err := f.DB.Collection("users").InsertOne(f.Ctx, bson.M{"_id": id, "email": "owner@example.test", "normalizedEmail": "owner@example.test", "password": string(hash), "isActive": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.Collection("tenants").InsertOne(f.Ctx, models.Tenant{ID: tenant, Slug: "company", IsActive: true}); err != nil {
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
	app.Get("/status", ManagementMFAStatus)
	for _, test := range []struct {
		name, plan, mode string
		allowed          bool
	}{
		{"missing plan", "", "", false},
		{"unknown plan", "gold", "", false},
		{"starter", models.PlanStarter, "off", false},
		{"downgraded with a requirement", models.PlanStarter, "all", true},
		{"pro", models.PlanPro, "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := f.DB.Collection("tenants").UpdateOne(f.Ctx, bson.M{"_id": tenant}, bson.M{"$set": bson.M{"plan": test.plan, "securityPolicy": models.TenantSecurityPolicy{MFAMode: test.mode}}}); err != nil {
				t.Fatal(err)
			}
			for path, method := range map[string]string{"/status": "GET", "/enroll": "POST"} {
				req := httptest.NewRequest(method, path, strings.NewReader(`{"password":"current-password"}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
				resp, err := app.Test(req, 10000)
				if err != nil {
					t.Fatal(err)
				}
				data, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				body := string(data)
				if path == "/status" {
					if resp.StatusCode != 200 || strings.Contains(body, `"upgradeRequired":true`) == test.allowed {
						t.Fatalf("status %d: %s", resp.StatusCode, body)
					}
				} else if test.allowed && resp.StatusCode != 200 || !test.allowed && (resp.StatusCode != 403 || !strings.Contains(body, "plan_upgrade_required")) {
					t.Fatalf("enroll %d: %s", resp.StatusCode, body)
				}
			}
		})
	}
}

func TestTenantPlanMongoLimitsRecordHistory(t *testing.T) {
	f := testmongo.New(t)
	defer OverrideCollaborationDatabase(f.DB)()
	previous := recordHistoryCollection
	recordHistoryCollection = func(tenantID, projectID string) *mongo.Collection { return f.DB.Collection("history") }
	t.Cleanup(func() { recordHistoryCollection = previous })
	tenant, project, record := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	if _, err := f.DB.Collection("tenants").InsertOne(f.Ctx, models.Tenant{ID: tenant, Slug: "company", IsActive: true}); err != nil {
		t.Fatal(err)
	}
	for _, days := range []int{1, 29, 31, 59, 61, 179, 181} {
		event := models.AuditLog{ID: primitive.NewObjectID(), TenantID: tenant.Hex(), ProjectID: project.Hex(), SchemaName: "customers", DocumentIDs: []primitive.ObjectID{record}, Action: "create", Timestamp: primitive.NewDateTimeFromTime(time.Now().AddDate(0, 0, -days)), After: bson.M{"_id": record}}
		if _, err := f.DB.Collection("history").InsertOne(f.Ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	app := fiber.New()
	app.Get("/:schemaName/:documentId", func(c *fiber.Ctx) error {
		c.Locals("tenantID", tenant.Hex())
		c.Locals("projectID", project.Hex())
		return c.Next()
	}, GetRecordHistory)
	for _, test := range []struct {
		plan         string
		status, days int
		events       int64
	}{{"", 403, 0, 0}, {models.PlanStarter, 403, 0, 0}, {models.PlanPro, 200, 30, 2}, {models.PlanCorporate, 200, 60, 4}, {models.PlanEnterprise, 200, 180, 6}} {
		if _, err := f.DB.Collection("tenants").UpdateOne(f.Ctx, bson.M{"_id": tenant}, bson.M{"$set": bson.M{"plan": test.plan}}); err != nil {
			t.Fatal(err)
		}
		resp, err := app.Test(httptest.NewRequest("GET", "/customers/"+record.Hex(), nil), 10000)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var page services.RecordHistoryPage
		_ = json.Unmarshal(data, &page)
		if resp.StatusCode != test.status || page.TotalItems != test.events || int64(len(page.Items)) != test.events || page.HistoryDays != test.days {
			t.Fatalf("plan %q: %d %s", test.plan, resp.StatusCode, data)
		}
		if test.status == 403 && !strings.Contains(string(data), "plan_upgrade_required") {
			t.Fatalf("plan %q: %s", test.plan, data)
		}
	}
}

func TestTenantPlanMongoLimitsAuditLogList(t *testing.T) {
	f := testmongo.New(t)
	defer OverrideCollaborationDatabase(f.DB)()
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	tenant, project := primitive.NewObjectID(), primitive.NewObjectID()
	if _, err := f.DB.Collection("tenants").InsertOne(f.Ctx, models.Tenant{ID: tenant, Slug: "company", IsActive: true}); err != nil {
		t.Fatal(err)
	}
	ago := func(days int) time.Time { return time.Now().UTC().AddDate(0, 0, -days) }
	for _, days := range []int{1, 29, 31, 59, 61, 179, 181} {
		event := models.AuditLog{ID: primitive.NewObjectID(), TenantID: tenant.Hex(), ProjectID: project.Hex(), Action: "update", Timestamp: primitive.NewDateTimeFromTime(ago(days))}
		if _, err := utils.GetProjectCollection(tenant.Hex(), project.Hex(), "audit_logs").InsertOne(f.Ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("tenantID", tenant.Hex())
		c.Locals("projectID", project.Hex())
		return c.Next()
	})
	app.Get("/", GetAuditLogs)
	app.Get("/config", GetAuditLogsConfig)
	old, recent := "startDate="+ago(365).Format(time.RFC3339), "startDate="+ago(10).Format(time.RFC3339)
	for _, test := range []struct {
		plan, query string
		status      int
		events      int
	}{
		{"", "", 403, 0}, {models.PlanStarter, old, 403, 0},
		{models.PlanPro, "", 200, 2}, {models.PlanCorporate, "", 200, 4}, {models.PlanEnterprise, "", 200, 6},
		{models.PlanPro, old, 200, 2}, {models.PlanPro, recent, 200, 1},
		{models.PlanPro, "endDate=" + ago(40).Format(time.RFC3339), 200, 0},
		{models.PlanCorporate, "endDate=" + ago(40).Format(time.RFC3339), 200, 1},
	} {
		if _, err := f.DB.Collection("tenants").UpdateOne(f.Ctx, bson.M{"_id": tenant}, bson.M{"$set": bson.M{"plan": test.plan}}); err != nil {
			t.Fatal(err)
		}
		resp, err := app.Test(httptest.NewRequest("GET", "/config", nil), 10000)
		if err != nil {
			t.Fatal(err)
		}
		config, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || strings.Contains(string(config), `"includedInPlan":true`) != (test.status == 200) {
			t.Fatalf("%+v config: %d %s", test, resp.StatusCode, config)
		}
		for _, paged := range []bool{false, true} {
			query := test.query
			if paged {
				query += "&page=1&limit=100"
			}
			resp, err := app.Test(httptest.NewRequest("GET", "/?"+query, nil), 10000)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != test.status {
				t.Fatalf("%+v: %d %s", test, resp.StatusCode, data)
			}
			if test.status == 403 {
				if !strings.Contains(string(data), "plan_upgrade_required") {
					t.Fatalf("%+v: %s", test, data)
				}
				continue
			}
			var items []map[string]any
			total := test.events
			if paged {
				var page struct {
					Items      []map[string]any `json:"items"`
					TotalItems int              `json:"totalItems"`
				}
				err = json.Unmarshal(data, &page)
				items, total = page.Items, page.TotalItems
			} else {
				err = json.Unmarshal(data, &items)
			}
			if err != nil || len(items) != test.events || total != test.events {
				t.Fatalf("%+v paged=%v: %s %v", test, paged, data, err)
			}
		}
	}
}
