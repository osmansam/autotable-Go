package controllers

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
)

func tenantSecurityService() *services.TenantSecurityService {
	return services.NewTenantSecurityService(collaborationDatabase(), os.Getenv("MANAGEMENT_MFA_ENCRYPTION_KEY"))
}
func tenantSecurityError(c *fiber.Ctx, err error) error {
	setAuthNoStoreHeaders(c)
	status, code, message := 503, "security_policy_unavailable", "Workspace security is temporarily unavailable."
	switch {
	case errors.Is(err, services.ErrPlanUpgradeRequired):
		return planUpgradeRequired(c)
	case errors.Is(err, services.ErrTenantSecurityInvalid):
		status, code, message = 400, "security_policy_invalid", "Check the workspace security settings and try again."
	case errors.Is(err, services.ErrTenantSecurityConflict):
		status, code, message = 409, "security_policy_changed", "Workspace security changed. Reload the settings before saving again."
	case errors.Is(err, services.ErrTenantSecurityReauthentication):
		status, code, message = 409, "security_reauthentication_required", "Enroll in two-factor authentication, then verify a fresh code to change workspace security."
	case errors.Is(err, services.ErrTenantSecurityUnavailable):
		status, code, message = 503, "security_enrollment_unavailable", "MFA enrollment must be available before a workspace requirement can be enabled."
	case errors.Is(err, services.ErrTenantMFAEnrollmentRequired):
		status, code, message = 403, "mfa_enrollment_required", "Set up two-factor authentication to access this workspace."
	case errors.Is(err, services.ErrManagementForbidden), errors.Is(err, repositories.ErrCollaborationInactive):
		status, code, message = 403, "security_policy_forbidden", "Only workspace owners and administrators can manage this policy."
	case errors.Is(err, repositories.ErrManagementSessionInvalid):
		status, code, message = 401, "security_session_expired", "Sign in again before changing workspace security."
	case errors.Is(err, services.ErrMFARequired), errors.Is(err, utils.ErrInvalidMFACode), errors.Is(err, services.ErrMFARateLimited), errors.Is(err, repositories.ErrManagementAccountInvalid), errors.Is(err, repositories.ErrManagementAccountDisabled):
		return managementMFAError(c, err)
	}
	return c.Status(status).JSON(responses.GeneralResponse{Status: status, Message: message, Data: fiber.Map{"code": code}})
}
func GetTenantSecurityPolicy(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	ctx, cancel := context.WithTimeout(c.UserContext(), 10*time.Second)
	defer cancel()
	principal, ok := middlewares.ManagementPrincipalFromContext(c)
	if !ok {
		return c.SendStatus(401)
	}
	service := tenantSecurityService()
	policy, plan, err := service.Get(ctx, principal)
	if err != nil {
		return tenantSecurityError(c, err)
	}
	account, ok := requireMFAAccount(c, ctx)
	if !ok {
		return nil
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Workspace security retrieved", Data: fiber.Map{"policy": policy, "actorMfaEnabled": account.MFA.Enabled, "enrollmentAvailable": service.EnrollmentAvailable(), "plan": plan}})
}
func UpdateTenantSecurityPolicy(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	ctx, cancel := context.WithTimeout(c.UserContext(), 15*time.Second)
	defer cancel()
	account, ok := requireMFAAccount(c, ctx)
	if !ok {
		return nil
	}
	var body struct {
		MFAMode  string `json:"mfaMode"`
		Version  int64  `json:"version"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decodeCollaborationBody(c, &body); err != nil {
		return tenantSecurityError(c, services.ErrTenantSecurityInvalid)
	}
	if err := reauthenticateMFAAccount(ctx, account, body.Password); err != nil {
		return tenantSecurityError(c, err)
	}
	proof, err := managementMFAService().Verify(ctx, account.ID, strings.TrimSpace(body.Code))
	if err != nil {
		return tenantSecurityError(c, err)
	}
	principal, ok := middlewares.ManagementPrincipalFromContext(c)
	if !ok {
		return c.SendStatus(401)
	}
	policy, err := tenantSecurityService().Save(ctx, principal, proof, account.AccountVersion, services.TenantSecurityPolicyInput{MFAMode: body.MFAMode, Version: body.Version})
	if err != nil {
		return tenantSecurityError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Workspace security saved", Data: policy})
}
func GetTenantSecurityHistory(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	ctx, cancel := context.WithTimeout(c.UserContext(), 10*time.Second)
	defer cancel()
	principal, ok := middlewares.ManagementPrincipalFromContext(c)
	if !ok {
		return c.SendStatus(401)
	}
	history, err := tenantSecurityService().History(ctx, principal, c.Query("cursor"))
	if err != nil {
		return tenantSecurityError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Workspace security history retrieved", Data: history})
}
