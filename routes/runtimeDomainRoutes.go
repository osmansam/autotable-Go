package routes

import (
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
	"time"
)

func RuntimeDomainRoutes(app *fiber.App) {
	limit := middlewares.RateLimit(middlewares.RateLimitPolicy{Name: "native_domain_runtime", Limit: 12000, Window: time.Minute, Subject: middlewares.RateLimitSubjectIP})
	app.Get("/api/v1/runtime/domains/resolve", limit, controllers.ResolveRuntimeDomain)
	app.Get("/api/v1/runtime/domains/project", limit, controllers.ResolveRuntimeProjectDomains)
}
