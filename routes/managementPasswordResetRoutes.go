package routes

import (
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
)

const passwordResetBase = "/api/v1/tenant/auth/password-reset"

func ManagementPasswordResetRoutes(app *fiber.App) {
	app.Get(passwordResetBase, middlewares.PublicRateLimit(), controllers.ManagementPasswordResetStatus)
	app.Post(passwordResetBase+"/request", middlewares.DefaultBodySizeLimit(), middlewares.AuthRateLimit(), controllers.InvitationMutationOrigin, controllers.PasswordResetFeature, controllers.RequestManagementPasswordReset)
	app.Post(passwordResetBase+"/complete", middlewares.DefaultBodySizeLimit(), middlewares.AuthRateLimit(), controllers.InvitationMutationOrigin, controllers.PasswordResetFeature, controllers.CompleteManagementPasswordReset)
}
