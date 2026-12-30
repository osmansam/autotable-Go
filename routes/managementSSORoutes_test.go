package routes

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
)

func TestSSOPrivateEndpointsRequireManagementAuthentication(t *testing.T) {
	app := fiber.New()
	ManagementSSORoutes(app)
	for _, r := range []struct{ method, path string }{{"GET", "config"}, {"PUT", "config"}, {"DELETE", "config"}, {"GET", "account"}, {"POST", "link"}, {"POST", "unlink"}} {
		resp, err := app.Test(httptest.NewRequest(r.method, "/api/v1/tenant/auth/sso/"+r.path, nil))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d", r.method, r.path, resp.StatusCode)
		}
	}
}
func TestSSOAdministrationUsesLiveTenantRoles(t *testing.T) {
	t.Setenv("TENANT_JWT_SECRET", "sso-route-contract-test-secret")
	allowManagementSessions(t)
	previous := routeManagementAuthorizer
	t.Cleanup(func() { routeManagementAuthorizer = previous })
	for _, role := range []string{models.TenantRoleOwner, models.TenantRoleAdmin, models.TenantRoleMember, models.TenantRoleBilling, models.TenantRoleAuditor} {
		routeManagementAuthorizer = collaborationRoutePolicy{tenantRoles: []string{role}}
		token, err := utils.GenerateTenantTokens("user", "owner@example.test", "tenant", "", []string{models.TenantRoleOwner}, "tenant")
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"config", "account", "link", "unlink"} {
			method := "GET"
			if path == "link" || path == "unlink" {
				method = "POST"
			}
			full := "/api/v1/tenant/auth/sso/" + path
			app := fiber.New()
			app.Add(method, full, strictManagementRouteHandlers(method, full, func(c *fiber.Ctx) error { return c.SendStatus(204) })...)
			req := httptest.NewRequest(method, full, nil)
			req.Header.Set("Authorization", "Bearer "+token.AccessToken)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			want := 204
			if path == "config" && role != models.TenantRoleOwner && role != models.TenantRoleAdmin {
				want = 403
			}
			if resp.StatusCode != want {
				t.Fatalf("%s %s: %d want %d", role, path, resp.StatusCode, want)
			}
		}
	}
}
