package controllers

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func managementMFAService() *services.ManagementMFAService {
	return services.NewManagementMFAService(repositories.NewManagementMFARepository(collaborationDatabase()), os.Getenv("MANAGEMENT_MFA_ENCRYPTION_KEY"))
}

// A factor change invalidates every old generation. Give this browser a fresh
// tenant session so background access checks cannot discard the recovery-code
// screen while the user saves their codes. Never upgrade evidence by rereading
// the new version: the mutation's expected generation must match on insertion.
func renewManagementMFASession(c *fiber.Ctx, evidence models.ManagementAuthEvidence) bool {
	principal, ok := middlewares.ManagementPrincipalFromContext(c)
	if !ok || principal.Scope != utils.TokenScopeTenant || principal.ProjectID != "" {
		return false
	}
	// Preserve tenant-bound SSO proof when renewing after a local factor change.
	binding := principal.ManagementAuthEvidence
	binding.MFAVersion, binding.MFAVerified = evidence.MFAVersion, evidence.MFAVerified
	tokens, err := utils.GenerateTenantTokens(principal.UserID, principal.Email, principal.TenantID, "", principal.TokenRoles, string(models.RoleScopeTenant), binding)
	if err == nil {
		err = startManagementSessionInDatabase(c.UserContext(), collaborationDatabase(), tokens)
	}
	if err != nil {
		log.Print("MFA settings saved; replacement management session could not be created")
		return false
	}
	utils.SetAuthCookies(c, utils.TokenScopeTenant, tenantCookieTokens(tokens))
	return true
}

func managementMFAError(c *fiber.Ctx, err error) error {
	setAuthNoStoreHeaders(c)
	status, code, message := 503, "mfa_unavailable", "Two-factor authentication is temporarily unavailable."
	switch {
	case errors.Is(err, services.ErrMFARequired):
		status, code, message = 401, "mfa_required", "Enter your authenticator code or a recovery code."
	case errors.Is(err, utils.ErrInvalidMFACode):
		status, code, message = 401, "mfa_invalid_code", "The verification code is invalid or has already been used."
	case errors.Is(err, services.ErrMFARateLimited):
		status, code, message = 429, "mfa_rate_limited", "Too many verification attempts. Try again in five minutes."
		c.Set("Retry-After", "300")
	case errors.Is(err, services.ErrMFAAlreadyEnabled):
		status, code, message = 409, "mfa_already_enabled", "Two-factor authentication is already enabled."
	case errors.Is(err, services.ErrMFAEnrollmentExpired):
		status, code, message = 410, "mfa_enrollment_expired", "Enrollment expired or was replaced. Start setup again."
	case errors.Is(err, services.ErrMFAConflict):
		status, code, message = 409, "mfa_state_changed", "Security settings changed. Sign in again and retry."
	case errors.Is(err, repositories.ErrManagementAccountInvalid), errors.Is(err, repositories.ErrManagementAccountDisabled):
		status, code, message = 401, "mfa_reauthentication_failed", "Your password could not be verified."
	case errors.Is(err, services.ErrCollaborationInvalid):
		status, code, message = 400, "mfa_invalid_request", "Check the security request and try again."
	}
	return c.Status(status).JSON(responses.GeneralResponse{Status: status, Message: message, Data: fiber.Map{"code": code}})
}

func managementMFAAccount(c *fiber.Ctx, ctx context.Context) (*models.User, error) {
	principal, ok := middlewares.ManagementPrincipalFromContext(c)
	if !ok {
		return nil, fiber.ErrUnauthorized
	}
	id, err := primitive.ObjectIDFromHex(principal.UserID)
	if err != nil {
		return nil, fiber.ErrUnauthorized
	}
	user, err := repositories.NewManagementAccountRepository(collaborationDatabase()).GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !user.IsActive {
		return nil, fiber.ErrUnauthorized
	}
	return user, nil
}

func requireMFAAccount(c *fiber.Ctx, ctx context.Context) (*models.User, bool) {
	setAuthNoStoreHeaders(c)
	user, err := managementMFAAccount(c, ctx)
	if err != nil {
		if errors.Is(err, fiber.ErrUnauthorized) {
			_ = c.Status(401).JSON(responses.GeneralResponse{Status: 401, Message: "Management authentication required"})
		} else {
			_ = managementMFAError(c, err)
		}
		return nil, false
	}
	return user, true
}

func reauthenticateMFAAccount(ctx context.Context, user *models.User, password string) error {
	account, err := repositories.NewManagementAccountRepository(collaborationDatabase()).AuthenticatePassword(ctx, user.Email, []byte(password))
	if err != nil {
		return err
	}
	if account.ID != user.ID {
		return repositories.ErrManagementAccountInvalid
	}
	return nil
}

// Only starting enrollment depends on the plan. Enrolled accounts keep signing
// in with their factor and can manage or disable it after a downgrade.
func mfaEnrollmentAllowed(c *fiber.Ctx, ctx context.Context) (bool, error) {
	principal, ok := middlewares.ManagementPrincipalFromContext(c)
	if !ok {
		return false, fiber.ErrUnauthorized
	}
	tenant, err := services.LoadActiveTenant(ctx, collaborationDatabase(), principal.TenantID)
	return services.MFAEnrollmentAllowed(tenant), err
}

func ManagementMFAStatus(c *fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.UserContext(), 10*time.Second)
	defer cancel()
	user, ok := requireMFAAccount(c, ctx)
	if !ok {
		return nil
	}
	allowed, err := mfaEnrollmentAllowed(c, ctx)
	if err != nil {
		return managementMFAError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Account security retrieved", Data: fiber.Map{"enabled": user.MFA.Enabled, "available": utils.ValidateMFAEncryptionKey(os.Getenv("MANAGEMENT_MFA_ENCRYPTION_KEY")) == nil, "recoveryCodesRemaining": len(user.MFA.RecoveryHashes), "upgradeRequired": !allowed}})
}

func BeginManagementMFA(c *fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.UserContext(), 10*time.Second)
	defer cancel()
	user, ok := requireMFAAccount(c, ctx)
	if !ok {
		return nil
	}
	allowed, err := mfaEnrollmentAllowed(c, ctx)
	if err != nil {
		return managementMFAError(c, err)
	}
	if !allowed {
		return planUpgradeRequired(c)
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeCollaborationBody(c, &body); err != nil {
		return managementMFAError(c, err)
	}
	if err := reauthenticateMFAAccount(ctx, user, body.Password); err != nil {
		return managementMFAError(c, err)
	}
	enrollment, err := managementMFAService().Begin(ctx, user.ID, user.Email)
	if err != nil {
		return managementMFAError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Scan the QR code, then verify a code to finish setup", Data: enrollment})
}

func ConfirmManagementMFA(c *fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.UserContext(), 10*time.Second)
	defer cancel()
	user, ok := requireMFAAccount(c, ctx)
	if !ok {
		return nil
	}
	var body struct {
		EnrollmentID string `json:"enrollmentId"`
		Code         string `json:"code"`
	}
	if err := decodeCollaborationBody(c, &body); err != nil {
		return managementMFAError(c, err)
	}
	result, err := managementMFAService().Confirm(ctx, user.ID, body.EnrollmentID, body.Code)
	if err != nil {
		return managementMFAError(c, err)
	}
	renewed := renewManagementMFASession(c, result.Evidence)
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Two-factor authentication enabled. Save your recovery codes.", Data: fiber.Map{"recoveryCodes": result.RecoveryCodes, "signInRequired": !renewed}})
}

func DisableManagementMFA(c *fiber.Ctx) error            { return managementMFAMutation(c, false) }
func RegenerateManagementMFARecovery(c *fiber.Ctx) error { return managementMFAMutation(c, true) }

func managementMFAMutation(c *fiber.Ctx, regenerate bool) error {
	ctx, cancel := context.WithTimeout(c.UserContext(), 10*time.Second)
	defer cancel()
	user, ok := requireMFAAccount(c, ctx)
	if !ok {
		return nil
	}
	var body struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decodeCollaborationBody(c, &body); err != nil {
		return managementMFAError(c, err)
	}
	if err := reauthenticateMFAAccount(ctx, user, body.Password); err != nil {
		return managementMFAError(c, err)
	}
	if regenerate {
		result, err := managementMFAService().RegenerateRecoveryCodes(ctx, user.ID, body.Code)
		if err != nil {
			return managementMFAError(c, err)
		}
		renewed := renewManagementMFASession(c, result.Evidence)
		return c.JSON(responses.GeneralResponse{Status: 200, Message: "Recovery codes replaced. Save them securely.", Data: fiber.Map{"recoveryCodes": result.RecoveryCodes, "signInRequired": !renewed}})
	}
	result, err := managementMFAService().Disable(ctx, user.ID, body.Code)
	if err != nil {
		return managementMFAError(c, err)
	}
	renewed := renewManagementMFASession(c, result.Evidence)
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Two-factor authentication disabled.", Data: fiber.Map{"signInRequired": !renewed}})
}
