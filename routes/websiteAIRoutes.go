package routes

import (
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
)

// WebsiteAIRoutes serves the Ozmishow admin with a project account, not a
// Tenant Panel management account.
func WebsiteAIRoutes(app *fiber.App) {
	const base = "/api/v1/:tenantSlug/:projectSlug/website-ai"
	app.Post(base+"/generate", middlewares.UploadBodySizeLimit(), middlewares.ProjectAuthentication, controllers.RequireWebsiteAdministrator, middlewares.WebsiteAIRateLimit(), controllers.GenerateWebsiteAI)
	app.Post(base+"/images", middlewares.UploadBodySizeLimit(), middlewares.ProjectAuthentication, controllers.RequireWebsiteAdministrator, middlewares.UploadRateLimit(), controllers.UploadWebsiteImage)
}
