package routes

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
)

func TestTenantSecurityEndpointsRequireManagementAuthentication(t *testing.T) {
	app := fiber.New()
	TenantSecurityRoutes(app)
	for _, endpoint := range []struct{ method, path string }{{"GET", "/api/v1/tenant/auth/security-policy"}, {"PUT", "/api/v1/tenant/auth/security-policy"}, {"GET", "/api/v1/tenant/auth/security-policy/history"}} {
		response, err := app.Test(httptest.NewRequest(endpoint.method, endpoint.path, nil))
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 401 || response.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d", endpoint.method, endpoint.path, response.StatusCode)
		}
	}
}

func TestTenantSecurityUsesLiveRolesAndTenantScope(t *testing.T) {
	t.Setenv("TENANT_JWT_SECRET", "tenant-policy-route-test-secret")
	allowManagementSessions(t)
	previous := routeManagementAuthorizer
	t.Cleanup(func() { routeManagementAuthorizer = previous })
	for _, scope := range []string{"tenant", "project"} {
		for _, role := range []string{models.TenantRoleOwner, models.TenantRoleAdmin, models.TenantRoleMember, models.TenantRoleBilling, models.TenantRoleAuditor} {
			routeManagementAuthorizer = collaborationRoutePolicy{tenantRoles: []string{role}, projectRoles: []string{models.ProjectRoleAdmin}}
			projectID := ""
			if scope == "project" {
				projectID = "project"
			}
			token, err := utils.GenerateTenantTokens("user", "owner@example.test", "tenant", projectID, []string{models.TenantRoleOwner}, scope)
			if err != nil {
				t.Fatal(err)
			}
			for _, endpoint := range []struct{ method, path string }{{"GET", "/api/v1/tenant/auth/security-policy"}, {"PUT", "/api/v1/tenant/auth/security-policy"}, {"GET", "/api/v1/tenant/auth/security-policy/history"}} {
				app := fiber.New()
				app.Add(endpoint.method, endpoint.path, strictManagementRouteHandlers(endpoint.method, endpoint.path, func(c *fiber.Ctx) error { return c.SendStatus(204) })...)
				request := httptest.NewRequest(endpoint.method, endpoint.path, nil)
				request.Header.Set("Authorization", "Bearer "+token.AccessToken)
				response, err := app.Test(request)
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				want := 403
				if scope == "tenant" && (role == models.TenantRoleOwner || role == models.TenantRoleAdmin) {
					want = 204
				}
				if response.StatusCode != want {
					t.Fatalf("%s %s %s: %d want %d", scope, role, endpoint.path, response.StatusCode, want)
				}
			}
		}
	}
}
