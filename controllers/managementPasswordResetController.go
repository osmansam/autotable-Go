package controllers

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
)

// Every accepted request takes this long, so timing does not reveal accounts.
const passwordResetResponseTime = 750 * time.Millisecond

func managementPasswordResetService() (*services.ManagementPasswordResetService, error) {
	cfg, keys, err := services.ValidateInvitationConfiguration()
	if err != nil {
		return nil, err
	}
	return services.NewManagementPasswordResetService(collaborationDatabase(), cfg, keys), nil
}

func passwordResetError(c *fiber.Ctx, status int, code, message string) error {
	return c.Status(status).JSON(responses.GeneralResponse{Status: status, Message: message, Data: fiber.Map{"code": code}})
}

func passwordResetUnavailable(c *fiber.Ctx, err error) error {
	log.Printf("Password reset unavailable: %v", err)
	return passwordResetError(c, 503, "password_reset_unavailable", "Password reset is temporarily unavailable. Please try again.")
}

func PasswordResetFeature(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	if !configs.PasswordResetEnabled() {
		return passwordResetError(c, 404, "password_reset_disabled", "Password reset is not available.")
	}
	return c.Next()
}

// ManagementPasswordResetStatus lets the sign-in page hide its link while the
// feature is off.
func ManagementPasswordResetStatus(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Password reset availability", Data: fiber.Map{"enabled": configs.PasswordResetEnabled()}})
}

func RequestManagementPasswordReset(c *fiber.Ctx) error {
	started := time.Now()
	var body struct {
		Email string `json:"email"`
	}
	if err := c.BodyParser(&body); err != nil || body.Email == "" {
		return passwordResetError(c, 400, "password_reset_invalid_request", "Enter your email address.")
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 10*time.Second)
	defer cancel()
	service, err := managementPasswordResetService()
	if err == nil {
		err = service.Request(ctx, body.Email)
	}
	if err != nil {
		return passwordResetUnavailable(c, err)
	}
	time.Sleep(time.Until(started.Add(passwordResetResponseTime)))
	return c.Status(202).JSON(responses.GeneralResponse{Status: 202, Message: "If this account exists, we sent an email with a reset link."})
}

func CompleteManagementPasswordReset(c *fiber.Ctx) error {
	var body struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := c.BodyParser(&body); err != nil {
		return passwordResetError(c, 400, "password_reset_invalid_request", "Check the new password and try again.")
	}
	password := []byte(body.Password)
	defer clear(password)
	ctx, cancel := context.WithTimeout(c.UserContext(), 10*time.Second)
	defer cancel()
	service, err := managementPasswordResetService()
	if err == nil {
		err = service.Complete(ctx, body.Token, password)
	}
	switch {
	case err == nil:
		return c.JSON(responses.GeneralResponse{Status: 200, Message: "Password changed. Sign in with your new password."})
	case errors.Is(err, services.ErrPasswordResetPassword):
		return passwordResetError(c, 400, "password_reset_weak_password", "Use a password between 8 and 72 characters.")
	case errors.Is(err, repositories.ErrPasswordResetInvalid):
		return passwordResetError(c, 410, "password_reset_invalid", "This link has expired or was already used. Request a new one.")
	default:
		return passwordResetUnavailable(c, err)
	}
}
