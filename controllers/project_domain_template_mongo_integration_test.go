//go:build integration

package controllers

import (
	"encoding/json"
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDomainMigrationTemplateCloneNeverCopiesClaimsPrimaryJobsOrRetiredInfrastructure(t *testing.T) {
	f := testmongo.New(t)
	restore := configs.OverrideIntegrationDatabase(f.DB)
	t.Cleanup(restore)
	t.Cleanup(OverrideCollaborationDatabase(f.DB))
	tenant, source, actor, schema, business, primary, credential := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	for name, doc := range map[string]interface{}{
		"tenants":                    models.Tenant{ID: tenant, Slug: "acme", IsActive: true},
		"projects":                   models.Project{ID: source, TenantID: tenant, TenantSlug: "acme", Slug: "starter", Name: "Starter", IsActive: true, IsTemplate: true, TemplateScope: "tenant", TemplateIncludeItems: true, PrimaryDomainID: primary, DomainVersion: 12},
		"project_domains":            models.ProjectDomain{ID: primary, TenantID: tenant, ProjectID: source, Hostname: "starter.example.com", Status: "active", DeploymentTargetID: "website"},
		"project_domain_jobs":        models.DomainJob{ID: primitive.NewObjectID(), TenantID: tenant, ProjectID: source, DomainID: primary, Kind: "check", Status: "queued"},
		"project_domain_authorities": models.DomainAuthority{ID: "website", Mode: "native", BindingHash: "fixture", Sources: []models.DomainLegacySource{{TenantID: tenant, ProjectID: source, SchemaID: schema, SchemaName: "domainInfrastructure", SchemaNames: []string{"domainInfrastructure"}}}},
		utils.GetProjectCollectionName(tenant.Hex(), source.Hex(), "domainInfrastructure"): bson.M{"_id": primitive.NewObjectID(), "hostname": "starter.example.com"},
		utils.GetProjectCollectionName(tenant.Hex(), source.Hex(), "domains"):              bson.M{"_id": primitive.NewObjectID(), "label": "Business domain model"},
	} {
		if _, err := f.DB.Collection(name).InsertOne(f.Ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	containers := f.DB.Collection(utils.GetProjectCollectionName(tenant.Hex(), source.Hex(), "containers"))
	_, err := containers.InsertMany(f.Ctx, []interface{}{models.ContainerModel{ID: schema, SchemaName: "domainInfrastructure", TenantID: &tenant, ProjectID: &source, Workflows: []models.DynamicWorkflow{{Name: "attach", Steps: []models.DynamicWorkflowStep{{Type: "call_api", Config: map[string]interface{}{"credentialId": credential.Hex(), "url": "https://api.vercel.com/v9/projects/prj_fixture/domains"}}}}}}, models.ContainerModel{ID: business, SchemaName: "domains", TenantID: &tenant, ProjectID: &source}})
	if err != nil {
		t.Fatal(err)
	}
	previous := nativeProjectDomainLifecycle.Load()
	ConfigureProjectDomainLifecycle(repositories.NewProjectDomainRepository(f.DB))
	t.Cleanup(func() { ConfigureProjectDomainLifecycle(previous) })
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("tenantID", tenant.Hex())
		c.Locals("tenantUserID", actor.Hex())
		return c.Next()
	})
	app.Post("/projects", CreateProject)
	body := `{"name":"Fresh project","slug":"fresh","templateProjectId":"` + source.Hex() + `","includeTemplateItems":true}`
	request := httptest.NewRequest("POST", "/projects", strings.NewReader(body)); request.Header.Set("Content-Type", "application/json")
	response, err := app.Test(request, 15000)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 201 {
		var result interface{}
		_ = json.NewDecoder(response.Body).Decode(&result)
		t.Fatalf("native template still requires retired provider workflow credentials: status=%d body=%v", response.StatusCode, result)
	}
	var target models.Project
	if err = f.DB.Collection("projects").FindOne(f.Ctx, bson.M{"tenantId": tenant, "slug": "fresh"}).Decode(&target); err != nil {
		t.Fatal(err)
	}
	if !target.PrimaryDomainID.IsZero() || target.DomainVersion != 0 || target.DomainDeletionPending {
		t.Fatalf("native project state was cloned: %+v", target)
	}
	for _, name := range []string{"project_domains", "project_domain_jobs"} {
		if n, _ := f.DB.Collection(name).CountDocuments(f.Ctx, bson.M{"projectId": target.ID}); n != 0 {
			t.Fatalf("copied %s rows=%d", name, n)
		}
	}
	meta := f.DB.Collection(utils.GetProjectCollectionName(tenant.Hex(), target.ID.Hex(), "containers"))
	if n, _ := meta.CountDocuments(f.Ctx, bson.M{"schemaName": "domainInfrastructure"}); n != 0 {
		t.Fatal("retired infrastructure cloned")
	}
	if n, _ := meta.CountDocuments(f.Ctx, bson.M{"schemaName": "domains"}); n != 1 {
		t.Fatal("legitimate business domains schema was omitted")
	}
	if n, _ := f.DB.Collection(utils.GetProjectCollectionName(tenant.Hex(), target.ID.Hex(), "domains")).CountDocuments(f.Ctx, bson.M{"label": "Business domain model"}); n != 1 {
		t.Fatal("business domain data was omitted")
	}
}
