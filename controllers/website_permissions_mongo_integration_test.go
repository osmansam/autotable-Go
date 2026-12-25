//go:build integration

package controllers

import (
	"encoding/json"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestWebsiteTemplatePermissionsProtectDraftsAndAdministration(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	t.Cleanup(OverrideCollaborationDatabase(f.DB))
	redisServer := miniredis.RunT(t)
	previousRedis := configs.RedisClient
	configs.RedisClient = redis.NewClient(&redis.Options{Addr: redisServer.Addr(), MaxRetries: -1})
	t.Cleanup(func() {
		configs.RedisClient.Close()
		configs.RedisClient = previousRedis
		configs.RedisCircuitRecordSuccess()
	})
	t.Setenv("JWT_SECRET", "website-permissions-fixture-secret-at-least-32-characters")
	tenant, project, actor := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	p := models.Project{ID: project, TenantID: tenant, TenantSlug: "northwind", Slug: "store", Name: "Website", Website: true, IsActive: true}
	for name, record := range map[string]interface{}{"tenants": models.Tenant{ID: tenant, Slug: "northwind", IsActive: true}, "projects": p} {
		if _, err := f.DB.Collection(name).InsertOne(f.Ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	if err := createDefaultSchemas(f.Ctx, tenant.Hex(), project.Hex(), true); err != nil {
		t.Fatal(err)
	}
	if err := installWebsiteStarter(f.Ctx, f.DB, p); err != nil {
		t.Fatal(err)
	}
	pageCol := f.DB.Collection(utils.GetProjectCollectionName(tenant.Hex(), project.Hex(), "sitePages"))
	if _, err := pageCol.InsertOne(f.Ctx, bson.M{"id": "private-page", "slug": "private", "status": "draft", "title": "Private draft"}); err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{"anonymous": ""}
	for _, role := range []string{"user", "admin"} {
		tok, err := utils.GenerateTokens(actor.Hex(), role, tenant.Hex(), project.Hex(), "northwind", "store")
		if err != nil {
			t.Fatal(err)
		}
		tokens[role] = tok.AccessToken
	}
	foreign, err := utils.GenerateTokens(actor.Hex(), "admin", primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex(), "other", "store")
	if err != nil {
		t.Fatal(err)
	}
	tokens["foreign"] = foreign.AccessToken
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("tenantID", tenant.Hex())
		c.Locals("projectID", project.Hex())
		return c.Next()
	})
	app.Get("/records", middlewares.ConditionalAuthentication("GetAllDynamicModelItems"), GetAllDynamicModelItems)
	app.Post("/records", middlewares.ConditionalAuthentication("CreateDynamicModelItem"), func(c *fiber.Ctx) error { return c.SendStatus(204) })
	app.Post("/workflow/:workflowName", middlewares.ConditionalAuthentication("ExecuteWorkflow"), ExecuteWorkflow)
	request := func(method, path, identity, body string) (int, []byte) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if tokens[identity] != "" {
			r.Header.Set("Authorization", "Bearer "+tokens[identity])
		}
		response, e := app.Test(r, 15000)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		data, _ := io.ReadAll(response.Body)
		return response.StatusCode, data
	}
	for _, tc := range []struct {
		method, identity string
		want             int
	}{{"GET", "anonymous", 401}, {"GET", "user", 403}, {"GET", "admin", 200}, {"GET", "foreign", 403}, {"POST", "anonymous", 401}, {"POST", "user", 403}, {"POST", "admin", 204}, {"POST", "foreign", 403}} {
		status, body := request(tc.method, "/records?schemaName=sitePages", tc.identity, `{"id":"attacker"}`)
		if status != tc.want {
			t.Fatalf("%s %s status=%d want=%d body=%s", tc.method, tc.identity, status, tc.want, body)
		}
	}
	if status, body := request("GET", "/records?schemaName=role", "anonymous", ""); status != 401 {
		t.Fatalf("anonymous role records exposed: %d %s", status, body)
	}
	if status, body := request("POST", "/workflow/reorderPageBlocks?schemaName=sitePages", "anonymous", `{"record":{}}`); status != 401 {
		t.Fatalf("anonymous edit workflow exposed: %d %s", status, body)
	}
	status, body := request("POST", "/workflow/loadPublicSite?schemaName=siteConfig", "anonymous", `{"record":{"status":"draft","schemaName":"auth"}}`)
	if status != 200 {
		t.Fatalf("public site index failed: %d %s", status, body)
	}
	if strings.Contains(string(body), "Private draft") || strings.Contains(string(body), "private-page") {
		t.Fatalf("public index leaked an unpublished page: %s", body)
	}
	if output := os.Getenv("WEBSITE_SITE_INDEX_BUNDLE"); output != "" {
		if err = os.WriteFile(output, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var envelope struct {
		Data struct {
			Pages []map[string]interface{} `json:"pages"`
		} `json:"data"`
	}
	if err = json.Unmarshal(body, &envelope); err != nil || len(envelope.Data.Pages) != 1 || envelope.Data.Pages[0]["status"] != "published" {
		t.Fatalf("published index invalid: %s %v", body, err)
	}
	status, body = request("POST", "/workflow/loadPublicPage?schemaName=siteConfig", "anonymous", `{"record":{"sitePath":[]}}`)
	if status != 200 || !strings.Contains(string(body), `"found":true`) {
		t.Fatalf("public homepage failed: %d %s", status, body)
	}
	status, body = request("POST", "/workflow/loadPublicPage?schemaName=siteConfig", "anonymous", `{"record":{"sitePath":["private"]}}`)
	if status != 200 || !strings.Contains(string(body), `"found":false`) {
		t.Fatalf("draft page is public: %d %s", status, body)
	}
}
