package routes

import (
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
)

// WebsiteAIRoutes serves the Ozmishow admin with a project account, not a
// Tenant Panel management account. Any signed-in account of the project may use
// it until Ozmishow has its own roles; the project rate limit bounds the spend.
func WebsiteAIRoutes(app *fiber.App) {
	const base = "/api/v1/:tenantSlug/:projectSlug/website-ai"
	app.Post(base+"/generate", middlewares.UploadBodySizeLimit(), middlewares.ProjectAuthentication, middlewares.WebsiteAIRateLimit(), controllers.GenerateWebsiteAI)
	app.Post(base+"/images", middlewares.UploadBodySizeLimit(), middlewares.ProjectAuthentication, middlewares.UploadRateLimit(), controllers.UploadWebsiteImage)
}
