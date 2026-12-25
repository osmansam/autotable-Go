//go:build integration

package controllers

import (
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func websiteLifecycleFixture(t *testing.T) (*testmongo.Fixture, primitive.ObjectID, func(method, path, body string) int) {
	t.Helper()
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	t.Cleanup(OverrideCollaborationDatabase(f.DB))
	previous := nativeDomainRoutingService.Load()
	t.Cleanup(func() { ConfigureDomainRoutingService(previous) })
	ConfigureDomainRoutingService(readyWebsiteTestHosting(t, f))
	if err := repositories.EnsureProjectIndexes(f.Ctx, f.DB); err != nil {
		t.Fatal(err)
	}
	tenant, actor := primitive.NewObjectID(), primitive.NewObjectID()
	if _, err := f.DB.Collection("tenants").InsertOne(f.Ctx, models.Tenant{ID: tenant, Slug: "northwind", IsActive: true}); err != nil {
		t.Fatal(err)
	}
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("tenantID", tenant.Hex())
		c.Locals("tenantUserID", actor.Hex())
		return c.Next()
	})
	app.Post("/projects", CreateProject)
	app.Patch("/projects/:id/template", UpdateProjectTemplate)
	app.Patch("/projects/:id", UpdateProject)
	app.Handler() // Build routes before concurrent requests.
	return f, tenant, func(method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req, 25000)
		if err != nil {
			t.Error(err)
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
}

const websiteCreateBody = `{"name":"Store","slug":"store","website":true}`

func TestWebsiteConcurrentCreationKeepsOneOwnerOfTheSlug(t *testing.T) {
	f, tenant, call := websiteLifecycleFixture(t)
	codes := make([]int, 4)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) { defer wg.Done(); codes[i] = call("POST", "/projects", websiteCreateBody) }(i)
	}
	wg.Wait()
	counts := map[int]int{}
	for _, code := range codes {
		counts[code]++
	}
	if counts[201] != 1 || counts[409] != 3 {
		t.Fatalf("concurrent creation: %v", codes)
	}
	if n, err := f.DB.Collection("projects").CountDocuments(f.Ctx, bson.M{"tenantId": tenant, "slug": "store"}); err != nil || n != 1 {
		t.Fatalf("projects=%d %v", n, err)
	}
	// Another tenant can still use the same slug.
	if _, err := f.DB.Collection("projects").InsertOne(f.Ctx, models.Project{ID: primitive.NewObjectID(), TenantID: primitive.NewObjectID(), Slug: "store"}); err != nil {
		t.Fatal(err)
	}
}

func TestWebsiteCannotBecomeOrBeUsedAsTemplate(t *testing.T) {
	f, tenant, call := websiteLifecycleFixture(t)
	if code := call("POST", "/projects", websiteCreateBody); code != 201 {
		t.Fatalf("create=%d", code)
	}
	var website models.Project
	if err := f.DB.Collection("projects").FindOne(f.Ctx, bson.M{"tenantId": tenant}).Decode(&website); err != nil {
		t.Fatal(err)
	}
	path := "/projects/" + website.ID.Hex() + "/template"
	if code := call("PATCH", path, `{"isTemplate":true}`); code != 409 {
		t.Fatalf("mark template=%d", code)
	}
	// A website marked before this rule is not cloned and can still be unmarked.
	if _, err := f.DB.Collection("projects").UpdateOne(f.Ctx, bson.M{"_id": website.ID}, bson.M{"$set": bson.M{"isTemplate": true, "templateScope": "tenant"}}); err != nil {
		t.Fatal(err)
	}
	if code := call("POST", "/projects", `{"name":"Copy","slug":"copy","templateProjectId":"`+website.ID.Hex()+`"}`); code != 403 {
		t.Fatalf("clone=%d", code)
	}
	if code := call("PATCH", path, `{"isTemplate":false}`); code != 200 {
		t.Fatalf("unmark=%d", code)
	}
}

func TestWebsiteCreationReclaimsOnlyAbandonedAttempts(t *testing.T) {
	f, tenant, call := websiteLifecycleFixture(t)
	stale := models.Project{ID: primitive.NewObjectID(), TenantID: tenant, Slug: "store", Name: "Store", Website: true, IsActive: true, Initializing: true, CreatedAt: time.Now()}
	projects := f.DB.Collection("projects")
	if _, err := projects.InsertOne(f.Ctx, stale); err != nil {
		t.Fatal(err)
	}
	leftover := GetCollectionNameForProject(tenant.Hex(), stale.ID.Hex(), "containers")
	if _, err := f.DB.Collection(leftover).InsertOne(f.Ctx, bson.M{"schemaName": "role"}); err != nil {
		t.Fatal(err)
	}
	if code := call("POST", "/projects", websiteCreateBody); code != 409 {
		t.Fatalf("running creation was replaced: %d", code)
	}
	if n, _ := projects.CountDocuments(f.Ctx, bson.M{"_id": stale.ID}); n != 1 {
		t.Fatal("running creation was deleted")
	}
	if _, err := projects.UpdateOne(f.Ctx, bson.M{"_id": stale.ID}, bson.M{"$set": bson.M{"createdAt": time.Now().Add(-time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	if code := call("POST", "/projects", websiteCreateBody); code != 201 {
		t.Fatalf("abandoned slug stayed blocked: %d", code)
	}
	if n, _ := projects.CountDocuments(f.Ctx, bson.M{"_id": stale.ID}); n != 0 {
		t.Fatal("abandoned project remains")
	}
	if names, _ := f.DB.ListCollectionNames(f.Ctx, bson.M{"name": leftover}); len(names) != 0 {
		t.Fatal("abandoned data remains")
	}
	// A completed project of any age is never reclaimed.
	if _, err := projects.UpdateOne(f.Ctx, bson.M{"tenantId": tenant, "slug": "store"}, bson.M{"$set": bson.M{"createdAt": time.Now().Add(-time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	if code := call("POST", "/projects", websiteCreateBody); code != 409 {
		t.Fatalf("completed website was replaced: %d", code)
	}
}
