//go:build integration

package controllers

import (
	"encoding/json"
	"errors"
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestWebsiteCreationInstallsIsolatedStarterForEachAuthenticatedTenant(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	t.Cleanup(OverrideCollaborationDatabase(f.DB))
	previous := nativeDomainRoutingService.Load()
	t.Cleanup(func() { ConfigureDomainRoutingService(previous) })
	ConfigureDomainRoutingService(readyWebsiteTestHosting(t, f))
	for _, slug := range []string{"northwind", "contoso", "ab"} {
		tenant, actor := primitive.NewObjectID(), primitive.NewObjectID()
		if _, err := f.DB.Collection("tenants").InsertOne(f.Ctx, models.Tenant{ID: tenant, Slug: slug, IsActive: true}); err != nil {
			t.Fatal(err)
		}
		app := fiber.New()
		app.Use(func(c *fiber.Ctx) error {
			c.Locals("tenantID", tenant.Hex())
			c.Locals("tenantUserID", actor.Hex())
			return c.Next()
		})
		app.Post("/projects", CreateProject)
		req := httptest.NewRequest("POST", "/projects", strings.NewReader(`{"name":"My website","slug":"store","website":true,"tenantId":"attacker"}`))
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req, 15000)
		if err != nil {
			t.Fatal(err)
		}
		var response map[string]interface{}
		json.NewDecoder(res.Body).Decode(&response)
		res.Body.Close()
		if res.StatusCode != 201 {
			t.Fatalf("create website: %d %v", res.StatusCode, response)
		}
		var project models.Project
		if err = f.DB.Collection("projects").FindOne(f.Ctx, bson.M{"tenantId": tenant, "slug": "store"}).Decode(&project); err != nil {
			t.Fatal(err)
		}
		raw, _ := bson.Marshal(project)
		var flags bson.M
		bson.Unmarshal(raw, &flags)
		if flags["website"] != true || flags["websiteUrl"] != websiteTestURL(slug) || project.Initializing {
			t.Fatalf("website not finalized: %v", flags)
		}
		for schema, want := range map[string]int64{"siteConfig": 1, "sitePages": 1, "visualBlocks": 1, "auth": 0, "role": 2} {
			col := f.DB.Collection(utils.GetProjectCollectionName(tenant.Hex(), project.ID.Hex(), schema))
			n, e := col.CountDocuments(f.Ctx, bson.M{})
			if e != nil || n != want {
				t.Fatalf("%s: %d %v", schema, n, e)
			}
		}
		var config bson.M
		if err = f.DB.Collection(utils.GetProjectCollectionName(tenant.Hex(), project.ID.Hex(), "siteConfig")).FindOne(f.Ctx, bson.M{}).Decode(&config); err != nil || config["projectKey"] != "store" {
			t.Fatalf("wrong project config: %v %v", config, err)
		}
		var loader models.ContainerModel
		if err = f.DB.Collection(utils.GetProjectCollectionName(tenant.Hex(), project.ID.Hex(), "containers")).FindOne(f.Ctx, bson.M{"schemaName": "siteConfig"}).Decode(&loader); err != nil {
			t.Fatal(err)
		}
		rendered, err := services.NewDynamicService().ExecuteWorkflow(f.Ctx, services.ExecuteWorkflowInput{AccessIdentityInput: services.AccessIdentityInput{IdentityKind: services.AccessIdentityCaller}, TenantID: tenant.Hex(), ProjectID: project.ID.Hex(), Schema: "siteConfig", WorkflowName: "loadPublicPage", Container: &loader, Record: map[string]interface{}{"sitePath": []string{}}})
		if err != nil {
			t.Fatalf("new website cannot render: %v", err)
		}
		rawPage, _ := json.Marshal(rendered.Data)
		var bundle map[string]interface{}
		json.Unmarshal(rawPage, &bundle)
		if bundle["found"] != true {
			t.Fatalf("homepage not found: %s", rawPage)
		}
		if output := os.Getenv("WEBSITE_WORKFLOW_BUNDLE"); output != "" {
			envelope, _ := json.Marshal(map[string]interface{}{"status": 200, "data": json.RawMessage(rawPage)})
			if err = os.WriteFile(output, envelope, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if bundle["config"].(map[string]interface{})["projectKey"] != "store" {
			t.Fatalf("rendered another project: %s", rawPage)
		}

		principal, err := nativeDomainRoutingService.Load().Authenticate(os.Getenv("WEBSITE_TEST_RUNTIME_TOKEN"))
		if err != nil {
			t.Fatal(err)
		}
		routing, err := nativeDomainRoutingService.Load().ResolveDomainRouting(f.Ctx, principal, strings.TrimPrefix(project.WebsiteURL, "https://"))
		if err != nil || routing.TenantID != tenant || routing.ProjectID != project.ID {
			t.Fatalf("created website cannot resolve to its owning tenant: %+v %v", routing, err)
		}

		// A retry with the same slug must fail without modifying the first website.
		req = httptest.NewRequest("POST", "/projects", strings.NewReader(`{"name":"My website","slug":"store","website":true}`))
		req.Header.Set("Content-Type", "application/json")
		res, err = app.Test(req, 15000)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 409 {
			t.Fatalf("duplicate website status=%d", res.StatusCode)
		}
	}
}

func TestWebsiteCreationRequiresSharedHostingAndRejectsTemplateOverrides(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	t.Cleanup(OverrideCollaborationDatabase(f.DB))
	tenant, actor := primitive.NewObjectID(), primitive.NewObjectID()
	f.DB.Collection("tenants").InsertOne(f.Ctx, models.Tenant{ID: tenant, Slug: "northwind", IsActive: true})
	previous := nativeDomainRoutingService.Load()
	ConfigureDomainRoutingService(nil)
	t.Cleanup(func() { ConfigureDomainRoutingService(previous) })
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("tenantID", tenant.Hex())
		c.Locals("tenantUserID", actor.Hex())
		return c.Next()
	})
	app.Post("/projects", CreateProject)
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"name":"Website","slug":"store","website":true}`, 503},
		{`{"name":"Website","slug":"store","website":true,"templateProjectId":"111111111111111111111111"}`, 400},
		{`{"name":"Website","slug":"store","website":true,"externalAPICredentialIds":["111111111111111111111111"]}`, 400},
	} {
		req := httptest.NewRequest("POST", "/projects", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req, 15000)
		if err != nil {
			t.Fatal(err)
		}
		if tc.status == 503 {
			var failure struct {
				Data struct {
					Code string `json:"code"`
				} `json:"data"`
			}
			if err = json.NewDecoder(res.Body).Decode(&failure); err != nil || failure.Data.Code != "website_hosting_not_configured" {
				t.Fatalf("missing setup diagnostic: %+v %v", failure, err)
			}
		}
		res.Body.Close()
		if res.StatusCode != tc.status {
			t.Fatalf("status=%d want %d", res.StatusCode, tc.status)
		}
	}
	if n, _ := f.DB.Collection("projects").CountDocuments(f.Ctx, bson.M{}); n != 0 {
		t.Fatal("invalid website persisted a project")
	}
}

func TestWebsiteSlugCannotInvalidateItsProvisionedAddress(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	t.Cleanup(OverrideCollaborationDatabase(f.DB))
	tenant, project := primitive.NewObjectID(), primitive.NewObjectID()
	f.DB.Collection("projects").InsertOne(f.Ctx, models.Project{ID: project, TenantID: tenant, Slug: "store", Website: true, WebsiteURL: "https://northwind--store.sites.example.com", IsActive: true})
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error { c.Locals("tenantID", tenant.Hex()); return c.Next() })
	app.Patch("/projects/:id", UpdateProject)
	req := httptest.NewRequest("PATCH", "/projects/"+project.Hex(), strings.NewReader(`{"slug":"renamed"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := app.Test(req, 15000)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatalf("website slug changed while its address/content stayed behind: status=%d", res.StatusCode)
	}
	var p models.Project
	f.DB.Collection("projects").FindOne(f.Ctx, bson.M{"_id": project}).Decode(&p)
	if p.Slug != "store" {
		t.Fatal("website identity mutated")
	}
}

func TestWebsiteInitializationFailureRollsBackAllOwnedData(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	t.Cleanup(OverrideCollaborationDatabase(f.DB))
	tenant, actor := primitive.NewObjectID(), primitive.NewObjectID()
	if _, err := f.DB.Collection("tenants").InsertOne(f.Ctx, models.Tenant{ID: tenant, Slug: "northwind", IsActive: true}); err != nil {
		t.Fatal(err)
	}
	previous := nativeDomainRoutingService.Load()
	t.Cleanup(func() { ConfigureDomainRoutingService(previous) })
	ConfigureDomainRoutingService(readyWebsiteTestHosting(t, f))
	admin := f.Client.Database("admin")
	// Skip project, membership, role schema/records and auth schema inserts, then
	// interrupt the starter's first insert. The fixture is disposable and serial.
	if err := admin.RunCommand(f.Ctx, bson.D{{Key: "configureFailPoint", Value: "failCommand"}, {Key: "mode", Value: bson.M{"skip": 5}}, {Key: "data", Value: bson.M{"failCommands": bson.A{"insert"}, "errorCode": 2}}}).Err(); err != nil {
		var commandError mongo.CommandError
		if errors.As(err, &commandError) && commandError.Code == 59 {
			t.Skip("MongoDB fixture does not enable test commands")
		}
		t.Fatalf("test-only MongoDB failure injection unavailable: %v", err)
	}
	t.Cleanup(func() {
		admin.RunCommand(f.Ctx, bson.D{{Key: "configureFailPoint", Value: "failCommand"}, {Key: "mode", Value: "off"}})
	})
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("tenantID", tenant.Hex())
		c.Locals("tenantUserID", actor.Hex())
		return c.Next()
	})
	app.Post("/projects", CreateProject)
	req := httptest.NewRequest("POST", "/projects", strings.NewReader(`{"name":"My website","slug":"store","website":true}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := app.Test(req, 15000)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 503 {
		t.Fatalf("incomplete website advertised success: %d", res.StatusCode)
	}
	for _, collection := range []string{"projects", "project_memberships", "external_api_credential_grants"} {
		n, e := f.DB.Collection(collection).CountDocuments(f.Ctx, bson.M{"tenantId": tenant})
		if e != nil || n != 0 {
			t.Fatalf("rollback left %s data: %d %v", collection, n, e)
		}
	}
	names, err := f.DB.ListCollectionNames(f.Ctx, bson.M{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if strings.HasPrefix(name, "tenant_"+tenant.Hex()+"_project_") {
			t.Fatalf("rollback left website collection %s", name)
		}
	}
}

func readyWebsiteTestHosting(t *testing.T, f *testmongo.Fixture) *services.DomainRoutingService {
	t.Helper()
	t.Setenv("WEBSITE_TEST_RUNTIME_TOKEN", "website-fixture-shared-runtime-secret-at-least-32-characters")
	target := models.DomainDeploymentTarget{ID: "sites", AllTenants: true, BaseDomains: []string{"sites.example.com"}}
	c := models.ProjectDomainConfig{Enabled: true, Targets: []models.DomainDeploymentTarget{target}, RuntimeCredentials: []models.DomainRuntimeCredential{{ID: "runtime", TargetID: "sites", AllTenants: true, TokenEnv: "WEBSITE_TEST_RUNTIME_TOKEN"}}}
	if _, err := f.DB.Collection("project_domain_authorities").InsertOne(f.Ctx, bson.M{"_id": "sites", "mode": "native", "bindingHash": models.DomainTargetBinding(target)}); err != nil {
		t.Fatal(err)
	}
	return services.NewDomainRoutingService(repositories.NewProjectDomainRepository(f.DB), c)
}

func websiteTestURL(tenant string) string {
	prefix := ""
	if len(tenant) == 2 {
		prefix = "t--"
	}
	return "https://" + prefix + tenant + "--store.sites.example.com"
}
