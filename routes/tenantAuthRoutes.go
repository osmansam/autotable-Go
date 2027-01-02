package routes

import (
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
)

// TenantAuthRoutes sets up all tenant authentication routes
func TenantAuthRoutes(app *fiber.App) {
	ManagementInvitationRoutes(app)
	ManagementSSORoutes(app)
	ManagementPasswordResetRoutes(app)
	TenantSecurityRoutes(app)
	app.Get("/api/v1/tenant/plan-usage", strictManagementRouteHandlers("GET", "/api/v1/tenant/plan-usage", middlewares.GeneralRateLimit(), controllers.GetPlanUsage)...)
	projectManagementAuth := app.Group("/api/v1/:tenantSlug/:projectSlug/tenant-auth")
	app.Get("/api/v1/:tenantSlug/:projectSlug/tenant-auth/session", strictManagementRouteHandlers("GET", "/api/v1/:tenantSlug/:projectSlug/tenant-auth/session", controllers.ManagementProjectSession)...)
	projectManagementAuth.Post("/refresh", middlewares.DefaultBodySizeLimit(), middlewares.PublicRateLimit(), controllers.ManagementProjectRefresh)
	projectManagementAuth.Post("/logout", middlewares.DefaultBodySizeLimit(), middlewares.PublicRateLimit(), controllers.ManagementProjectLogout)

	// Public routes (no authentication required)
	tenantAuth := app.Group("/api/v1/tenant/auth")

	// Register new user and create tenant
	tenantAuth.Post("/register", middlewares.DefaultBodySizeLimit(), middlewares.AuthRateLimit(), controllers.TenantRegister)

	// Login to tenant
	tenantAuth.Post("/login", middlewares.DefaultBodySizeLimit(), middlewares.AuthRateLimit(), controllers.TenantLogin)
	tenantAuth.Get("/session", middlewares.PublicRateLimit(), controllers.TenantSession)

	// Refresh access token
	tenantAuth.Post("/refresh", middlewares.DefaultBodySizeLimit(), middlewares.PublicRateLimit(), controllers.TenantRefreshToken)

	// Get current user info
	app.Get("/api/v1/tenant/auth/me", strictManagementRouteHandlers("GET", "/api/v1/tenant/auth/me", middlewares.GeneralRateLimit(), controllers.GetCurrentUser)...)
	app.Get("/api/v1/tenant/auth/mfa", strictManagementRouteHandlers("GET", "/api/v1/tenant/auth/mfa", middlewares.GeneralRateLimit(), controllers.ManagementMFAStatus)...)
	for _, route := range []struct {
		path    string
		handler fiber.Handler
	}{
		{"/api/v1/tenant/auth/mfa/enroll", controllers.BeginManagementMFA},
		{"/api/v1/tenant/auth/mfa/confirm", controllers.ConfirmManagementMFA},
		{"/api/v1/tenant/auth/mfa/disable", controllers.DisableManagementMFA},
		{"/api/v1/tenant/auth/mfa/recovery-codes", controllers.RegenerateManagementMFARecovery},
	} {
		app.Post(route.path, strictManagementRouteHandlers("POST", route.path, middlewares.DefaultBodySizeLimit(), middlewares.AuthRateLimit(), route.handler)...)
	}

	// Switch to project context (requires tenant auth)
	app.Post("/api/v1/tenant/auth/switch-project", strictManagementRouteHandlers("POST", "/api/v1/tenant/auth/switch-project", middlewares.GeneralRateLimit(), middlewares.DefaultBodySizeLimit(), controllers.SwitchToProject)...)

	// Logout remains callable when the access token has expired so cookies can be cleared.
	tenantAuth.Post("/logout", middlewares.DefaultBodySizeLimit(), middlewares.PublicRateLimit(), controllers.TenantLogout)
}
