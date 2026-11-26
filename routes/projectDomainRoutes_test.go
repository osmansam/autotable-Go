package routes

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
)

func TestDomainManagementRoutesRequireProjectAdministrator(t *testing.T) {
	t.Setenv("TENANT_JWT_SECRET", "domain-management-contract-secret")
	allowManagementSessions(t)
	t.Cleanup(middlewares.OverrideManagementProjectResolver(func(*fiber.Ctx) (string, string, error) { return "tenant", "project", nil }))
	previous := routeManagementAuthorizer
	t.Cleanup(func() { routeManagementAuthorizer = previous })
	for _, role := range []string{models.ProjectRoleAdmin, models.ProjectRoleDeveloper, models.ProjectRoleEditor, models.ProjectRoleViewer, models.ProjectRoleSupport} {
		routeManagementAuthorizer = collaborationRoutePolicy{[]string{models.TenantRoleMember}, []string{role}}
		tokens, err := utils.GenerateTenantTokens("user", "user@example.com", "tenant", "project", []string{models.ProjectRoleAdmin}, "project")
		if err != nil {
			t.Fatal(err)
		}
		app := fiber.New()
		ProjectDomainRoutes(app)
		for _, tc := range []struct{ method, path string }{
			{"GET", "/api/v1/acme/shop/domains"}, {"POST", "/api/v1/acme/shop/domains"}, {"POST", "/api/v1/acme/shop/domains/id/verify"}, {"POST", "/api/v1/acme/shop/domains/id/primary"}, {"DELETE", "/api/v1/acme/shop/domains/id"},
		} {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			want := 403
			if tc.method == "GET" || role == models.ProjectRoleAdmin {
				want = 404
			} // Native service intentionally unconfigured in contract tests.
			if res.StatusCode != want {
				t.Errorf("%s %s role=%s status=%d want=%d", tc.method, tc.path, role, res.StatusCode, want)
			}
		}
	}
}
func TestDomainManagementRuntimeIdentityRejected(t *testing.T) {
	t.Setenv("JWT_SECRET", "domain-runtime-contract-secret")
	tokens, err := utils.GenerateTokens("user", "admin", "tenant", "project", "acme", "shop")
	if err != nil {
		t.Fatal(err)
	}
	app := fiber.New()
	ProjectDomainRoutes(app)
	req := httptest.NewRequest("POST", "/api/v1/acme/shop/domains", nil)
	req.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatalf("application admin became infrastructure manager: %d", res.StatusCode)
	}
}

func TestDomainManagementInventoryDetectsUncontractedRoute(t *testing.T){
	if err:=validateManagementRouteInventory([]fiber.Route{{Method:"POST",Path:projectDomainsBase}},nil);err==nil{t.Fatal("domain infrastructure route escaped management inventory")}
}
