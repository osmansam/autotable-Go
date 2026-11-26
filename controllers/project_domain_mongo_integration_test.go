//go:build integration

package controllers

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestDomainManagementHTTPQueuedStateAndLivePermission(t *testing.T) {
	f := testmongo.New(t)
	repo := repositories.NewProjectDomainRepository(f.DB)
	if err := repo.EnsureIndexes(f.Ctx); err != nil {
		t.Fatal(err)
	}
	user, tenant, project := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	for collection, doc := range map[string]interface{}{
		"users": models.User{ID: user, IsActive: true}, "tenants": models.Tenant{ID: tenant, Slug: "acme", IsActive: true}, "projects": models.Project{ID: project, TenantID: tenant, TenantSlug: "acme", Slug: "shop", IsActive: true},
		"tenant_memberships":         models.TenantMembership{ID: primitive.NewObjectID(), TenantID: tenant, UserID: user, Roles: []string{models.TenantRoleMember}, Status: models.MembershipStatusActive},
		"project_memberships":        models.ProjectMembership{ID: primitive.NewObjectID(), TenantID: tenant, ProjectID: project, UserID: user, Roles: []string{models.ProjectRoleAdmin}, Status: models.MembershipStatusActive},
		"project_domain_authorities": bson.M{"_id": "shared", "mode": "native", "generation": int64(1)},
	} {
		if _, err := f.DB.Collection(collection).InsertOne(f.Ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	policy := models.DefaultDomainPolicy()
	policy.MaxDomainsProject = 1
	config := models.ProjectDomainConfig{Enabled: true, Policy: policy, Targets: []models.DomainDeploymentTarget{{ID: "shared", Provider: "vercel", ProjectID: "prj_test", TenantIDs: []primitive.ObjectID{tenant}, BaseDomains: []string{"platform.example.com"}}}}
	svc := services.NewProjectDomainService(repo, services.NewManagementAuthorizationService(repositories.NewManagementMembershipRepositoryWithDatabase(f.DB)), services.ConfiguredDomainAllowance{Policy: policy}, config)
	previous := nativeProjectDomainService.Load()
	ConfigureProjectDomainService(svc)
	t.Cleanup(func() { ConfigureProjectDomainService(previous) })
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals(middlewares.ManagementPrincipalLocalKey, models.ManagementPrincipal{UserID: user.Hex(), TenantID: tenant.Hex(), ProjectID: project.Hex(), Scope: "project", RoleScope: "project", TokenRoles: []string{models.ProjectRoleAdmin}})
		return c.Next()
	})
	app.Post("/domains", CreateProjectDomain)
	app.Get("/domains", ListProjectDomains)
	app.Post("/domains/:id/verify", VerifyProjectDomain)
	request := func(method, path, body string) (int, []byte) {
		t.Helper()
		res, err := app.Test(httptest.NewRequest(method, path, strings.NewReader(body)), 5000)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, data
	}
	status, body := request("POST", "/domains", `{"hostname":"WWW.Customer.EXAMPLE."}`)
	var added struct {
		Data models.ProjectDomain `json:"data"`
	}
	if err := json.Unmarshal(body, &added); err != nil {
		t.Fatal(err)
	}
	if status != 202 || added.Data.Status != "pending" || added.Data.Hostname != "www.customer.example" || added.Data.Challenge.Value == "" {
		t.Fatalf("new domain was not queued with DNS proof: %d %s", status, body)
	}
	for _, private := range []string{"deploymentTargetId", "tokenEnv", "attachmentProvenance", "prj_test"} {
		if strings.Contains(string(body), private) {
			t.Fatalf("internal provider metadata leaked: %s", body)
		}
	}
	status, body = request("GET", "/domains", "")
	if status != 200 || !strings.Contains(string(body), `"projectLimit":1`) {
		t.Fatalf("domain allowance contract not exposed: %d %s", status, body)
	}
	status, body = request("POST", "/domains", `{"hostname":"other.example.com"}`)
	if status != 409 || !strings.Contains(string(body), "domain_quota_exceeded") {
		t.Fatalf("quota boundary: %d %s", status, body)
	}
	status, _ = request("POST", "/domains", `{"hostname":"bad.example.com","projectId":"other"}`)
	if status != 400 {
		t.Fatalf("body ownership injection status=%d", status)
	}
	_, _ = f.DB.Collection("project_memberships").UpdateOne(f.Ctx, bson.M{"userId": user, "projectId": project}, bson.M{"$set": bson.M{"roles": bson.A{models.ProjectRoleDeveloper}}})
	status, _ = request("POST", "/domains/"+added.Data.ID.Hex()+"/verify", `{}`)
	if status != 403 {
		t.Fatalf("stale token role overrode live developer restriction: %d", status)
	}
	status, _ = request("GET", "/domains", "")
	if status != 200 {
		t.Fatalf("developer cannot view domains: %d", status)
	}
}
