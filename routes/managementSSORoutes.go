package routes

import (
	"context"
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
	"time"
)

func ManagementSSORoutes(app *fiber.App) {
	app.Use("/api/v1/tenant/auth/sso", func(c *fiber.Ctx) error {
		c.Set("Cache-Control", "no-store")
		c.Set("Pragma", "no-cache")
		c.Set("Referrer-Policy", "no-referrer")
		ctx, cancel := context.WithTimeout(c.UserContext(), 25*time.Second)
		defer cancel()
		c.SetUserContext(ctx)
		return c.Next()
	})
	for _, r := range []struct {
		method, path string
		handler      fiber.Handler
	}{
		{"GET", "config", controllers.ManagementSSOConfig}, {"PUT", "config", controllers.SaveManagementSSOConfig}, {"DELETE", "config", controllers.RemoveManagementSSOConfig},
		{"GET", "account", controllers.ManagementSSOAccount}, {"POST", "link", controllers.LinkManagementSSO}, {"POST", "unlink", controllers.UnlinkManagementSSO},
	} {
		path := "/api/v1/tenant/auth/sso/" + r.path
		app.Add(r.method, path, strictManagementRouteHandlers(r.method, path, middlewares.DefaultBodySizeLimit(), middlewares.AuthRateLimit(), r.handler)...)
	}
	app.Post("/api/v1/tenant/auth/sso/start", middlewares.DefaultBodySizeLimit(), middlewares.AuthRateLimit(), controllers.StartManagementSSO)
	app.Get("/api/v1/tenant/auth/sso/callback", middlewares.AuthRateLimit(), controllers.ManagementSSOCallback)
	app.Post("/api/v1/tenant/auth/sso/complete", middlewares.DefaultBodySizeLimit(), middlewares.AuthRateLimit(), controllers.CompleteManagementSSO)
}
