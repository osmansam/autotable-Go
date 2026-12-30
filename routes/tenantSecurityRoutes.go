package routes

import (
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
)

func TenantSecurityRoutes(app *fiber.App) {
	app.Use("/api/v1/tenant/auth/security-policy", func(c *fiber.Ctx) error {
		c.Set("Cache-Control", "no-store")
		c.Set("Pragma", "no-cache")
		return c.Next()
	})
	for _, route := range []struct {
		method, path string
		handler      fiber.Handler
	}{
		{"GET", "/api/v1/tenant/auth/security-policy", controllers.GetTenantSecurityPolicy},
		{"PUT", "/api/v1/tenant/auth/security-policy", controllers.UpdateTenantSecurityPolicy},
		{"GET", "/api/v1/tenant/auth/security-policy/history", controllers.GetTenantSecurityHistory},
	} {
		app.Add(route.method, route.path, strictManagementRouteHandlers(route.method, route.path, middlewares.DefaultBodySizeLimit(), middlewares.AuthRateLimit(), route.handler)...)
	}
}
