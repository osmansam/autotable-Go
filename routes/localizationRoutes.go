package routes

import (
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
)

func LocalizationRoutes(app *fiber.App) {
	registerLocalizationRoutes(app, controllers.GetRuntimeLocaleSettings, controllers.GetRuntimeTranslations, controllers.SaveRuntimeLocalePreference)
}

func registerLocalizationRoutes(app *fiber.App, settingsHandler, translationsHandler, preferenceHandler fiber.Handler) {
	group := app.Group("/api/v1/:tenantSlug/:projectSlug/localization")
	group.Use(middlewares.GeneralRateLimit())
	group.Get("/settings", middlewares.SearchRateLimit(), settingsHandler)
	group.Get("/translations", middlewares.SearchRateLimit(), translationsHandler)
	// Website editors translate the records they may already edit; see
	// RequireTranslationEditor. AI generation and its jobs stay management-only
	// and are served by the protected /tenant/projects/:id localization routes.
	group.Get("/editor/translations",
		middlewares.ProjectAuthentication,
		controllers.RequireTranslationEditor,
		middlewares.SearchRateLimit(),
		controllers.GetEditorTranslations,
	)
	group.Post("/reconcile",
		middlewares.ProjectAuthentication,
		controllers.RequireTranslationEditor,
		middlewares.DefaultBodySizeLimit(),
		middlewares.WriteRateLimit(),
		controllers.ReconcileRuntimeProjectTranslations,
	)
	group.Patch("/translations/:locale/:key",
		middlewares.ProjectAuthentication,
		controllers.RequireTranslationEditor,
		middlewares.DefaultBodySizeLimit(),
		middlewares.WriteRateLimit(),
		controllers.UpdateRuntimeProjectTranslation,
	)
	group.Put(
		"/preference",
		middlewares.ProjectAuthentication,
		middlewares.DefaultBodySizeLimit(),
		middlewares.WriteRateLimit(),
		preferenceHandler,
	)
}
