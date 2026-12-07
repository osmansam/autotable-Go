package routes

import (
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/services"
)

const projectDomainsBase = "/api/v1/:tenantSlug/:projectSlug/domains"

func init() {
	for _, route := range []struct{ method, path string }{
		{"GET", projectDomainsBase}, {"POST", projectDomainsBase}, {"POST", projectDomainsBase + "/:id/verify"}, {"POST", projectDomainsBase + "/:id/primary"}, {"DELETE", projectDomainsBase + "/:id"},
	} {
		permission := services.PermissionProjectDomainsManage
		if route.method == "GET" {
			permission = services.PermissionProjectDomainsRead
		}
		approvedManagementRouteContracts = append(approvedManagementRouteContracts, contract(route.method, route.path, IdentityManagement, ManagementScopeProject, permission))
	}
}
func ProjectDomainRoutes(app *fiber.App) {
	app.Get(projectDomainsBase, strictManagementRouteHandlers("GET", projectDomainsBase, middlewares.GeneralRateLimit(), controllers.ListProjectDomains)...)
	for _, route := range []struct {
		method, path string
		handler      fiber.Handler
	}{
		{"POST", projectDomainsBase, controllers.CreateProjectDomain}, {"POST", projectDomainsBase + "/:id/verify", controllers.VerifyProjectDomain}, {"POST", projectDomainsBase + "/:id/primary", controllers.MakePrimaryProjectDomain}, {"DELETE", projectDomainsBase + "/:id", controllers.RemoveProjectDomain},
	} {
		app.Add(route.method, route.path, strictManagementRouteHandlers(route.method, route.path, middlewares.DefaultBodySizeLimit(), middlewares.WriteRateLimit(), route.handler)...)
	}
}
