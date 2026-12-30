package controllers

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func managementSSOSettings() services.SSOSettings { return services.SSOSettingsFromEnvironment() }

var managementSSOService = func() *services.ManagementSSOService {
	return services.NewManagementSSOService(collaborationDatabase(), managementSSOSettings())
}

func managementSSOError(c *fiber.Ctx, err error) error {
	setAuthNoStoreHeaders(c)
	status, code, message := 503, "sso_unavailable", "Company sign-in is unavailable. Use your password or contact your administrator."
	switch {
	case errors.Is(err, services.ErrSSOInvalid), errors.Is(err, repositories.ErrManagementSessionInvalid), errors.Is(err, repositories.ErrCollaborationInactive):
		status, code, message = 400, "sso_invalid_request", "This company sign-in request expired or security settings changed. Start again."
	case errors.Is(err, services.ErrSSONotLinked):
		status, code, message = 403, "sso_not_linked", "Sign in with your password and link your company identity in Account security first."
	case errors.Is(err, services.ErrManagementForbidden):
		status, code, message = 403, "sso_forbidden", "You do not have access to this company sign-in setting."
	case errors.Is(err, services.ErrMFARequired), errors.Is(err, utils.ErrInvalidMFACode), errors.Is(err, services.ErrMFARateLimited), errors.Is(err, services.ErrMFAConflict), errors.Is(err, repositories.ErrManagementAccountInvalid), errors.Is(err, repositories.ErrManagementAccountDisabled):
		return managementMFAError(c, err)
	}
	return c.Status(status).JSON(responses.GeneralResponse{Status: status, Message: message, Data: fiber.Map{"code": code}})
}
func ssoPrincipalIDs(c *fiber.Ctx) (primitive.ObjectID, primitive.ObjectID, error) {
	p, ok := middlewares.ManagementPrincipalFromContext(c)
	if !ok || p.Scope != utils.TokenScopeTenant {
		return primitive.NilObjectID, primitive.NilObjectID, services.ErrManagementForbidden
	}
	user, e1 := primitive.ObjectIDFromHex(p.UserID)
	tenant, e2 := primitive.ObjectIDFromHex(p.TenantID)
	if e1 != nil || e2 != nil {
		return user, tenant, services.ErrManagementForbidden
	}
	return user, tenant, nil
}
func ManagementSSOConfig(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	_, tenant, err := ssoPrincipalIDs(c)
	if err != nil {
		return managementSSOError(c, err)
	}
	config, err := managementSSOService().Config(c.UserContext(), tenant)
	if err != nil {
		return managementSSOError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Company sign-in settings retrieved", Data: fiber.Map{"available": managementSSOService().Available(), "connection": config, "callbackUrl": managementSSOSettings().CallbackURL}})
}
func SaveManagementSSOConfig(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	user, tenant, err := ssoPrincipalIDs(c)
	if err != nil {
		return managementSSOError(c, err)
	}
	var body services.SSOConfigInput
	if err := decodeCollaborationBody(c, &body); err != nil {
		return managementSSOError(c, services.ErrSSOInvalid)
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 25*time.Second)
	defer cancel()
	config, err := managementSSOService().SaveConfig(ctx, user, tenant, body)
	if err != nil {
		return managementSSOError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Company sign-in settings saved", Data: config})
}
func RemoveManagementSSOConfig(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	user, tenant, err := ssoPrincipalIDs(c)
	if err != nil {
		return managementSSOError(c, err)
	}
	if err := managementSSOService().RemoveConfig(c.UserContext(), user, tenant); err != nil {
		return managementSSOError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Company sign-in removed", Data: fiber.Map{"removed": true}})
}
func ManagementSSOAccount(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	user, tenant, err := ssoPrincipalIDs(c)
	if err != nil {
		return managementSSOError(c, err)
	}
	service := managementSSOService()
	linked, err := service.Linked(c.UserContext(), user, tenant)
	if err != nil {
		return managementSSOError(c, err)
	}
	connection, err := service.Config(c.UserContext(), tenant)
	if err != nil {
		return managementSSOError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Company identity retrieved", Data: fiber.Map{"linked": linked, "available": service.Available() && connection != nil && connection.Enabled}})
}
func LinkManagementSSO(c *fiber.Ctx) error   { return managementSSOAccountMutation(c, false) }
func UnlinkManagementSSO(c *fiber.Ctx) error { return managementSSOAccountMutation(c, true) }
func managementSSOAccountMutation(c *fiber.Ctx, unlink bool) error {
	setAuthNoStoreHeaders(c)
	if !enforceAuthMutationOrigin(c) {
		return nil
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 25*time.Second)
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
		return managementSSOError(c, services.ErrSSOInvalid)
	}
	if err := reauthenticateMFAAccount(ctx, user, body.Password); err != nil {
		return managementSSOError(c, err)
	}
	proof, err := managementMFAService().Verify(ctx, user.ID, strings.TrimSpace(body.Code))
	if err != nil {
		return managementSSOError(c, err)
	}
	p, _ := middlewares.ManagementPrincipalFromContext(c)
	_, tenant, err := ssoPrincipalIDs(c)
	if err != nil {
		return managementSSOError(c, err)
	}
	if proof.MFAVersion != p.MFAVersion || proof.MFAVerified != p.MFAVerified {
		return managementSSOError(c, services.ErrSSOInvalid)
	}
	if unlink {
		if err := managementSSOService().Unlink(ctx, user.ID, tenant, proof, user.AccountVersion); err != nil {
			return managementSSOError(c, err)
		}
		signInRequired := p.SSOConnectionID != ""
		if signInRequired {
			utils.ClearAuthCookies(c, utils.TokenScopeTenant)
			utils.ClearSSOCookie(c, "browser")
			utils.ClearSSOCookie(c, "completion")
		}
		return c.JSON(responses.GeneralResponse{Status: 200, Message: "Company identity unlinked. Sign in with your password.", Data: fiber.Map{"linked": false, "signInRequired": signInRequired}})
	}
	var organization models.Tenant
	if err := collaborationDatabase().Collection("tenants").FindOne(ctx, bson.M{"_id": tenant, "isActive": true}).Decode(&organization); err != nil {
		return managementSSOError(c, err)
	}
	result, err := managementSSOService().Start(ctx, organization.Slug, &p, user.AccountVersion)
	if err != nil {
		return managementSSOError(c, err)
	}
	utils.SetSSOCookie(c, "browser", result.Browser)
	utils.ClearSSOCookie(c, "completion")
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Continue with your company provider", Data: result})
}
func StartManagementSSO(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	if !enforceAuthMutationOrigin(c) {
		return nil
	}
	if managementSSOSettings().Validate() != nil {
		return managementSSOError(c, services.ErrSSOUnavailable)
	}

	var body struct {
		TenantSlug string `json:"tenantSlug"`
	}
	if err := decodeCollaborationBody(c, &body); err != nil || len(body.TenantSlug) > 120 {
		return managementSSOError(c, services.ErrSSOInvalid)
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 25*time.Second)
	defer cancel()
	result, err := managementSSOService().Start(ctx, body.TenantSlug, nil, 0)
	if err != nil {
		return managementSSOError(c, err)
	}
	utils.SetSSOCookie(c, "browser", result.Browser)
	utils.ClearSSOCookie(c, "completion")
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Continue with your company provider", Data: result})
}
func ManagementSSOCallback(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	c.Set("Referrer-Policy", "no-referrer")
	settings := managementSSOSettings()
	if settings.Validate() != nil {
		return managementSSOError(c, services.ErrSSOUnavailable)
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 25*time.Second)
	defer cancel()
	code := c.Query("code")
	if c.Query("error") != "" {
		code = ""
	}
	ticket, err := managementSSOService().Callback(ctx, c.Query("state"), c.Cookies(utils.SSOCookieName("browser")), code)
	if err != nil {
		utils.ClearSSOCookie(c, "completion")
		utils.ClearSSOCookie(c, "browser")
		reason := "failed"
		if errors.Is(err, services.ErrSSONotLinked) {
			reason = "not_linked"
		}
		return c.Redirect(settings.PanelURL+"?result="+reason, fiber.StatusSeeOther)
	}
	utils.SetSSOCookie(c, "completion", ticket)
	return c.Redirect(settings.PanelURL, fiber.StatusSeeOther)
}
func CompleteManagementSSO(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	if !enforceAuthMutationOrigin(c) {
		return nil
	}
	if managementSSOSettings().Validate() != nil {
		return managementSSOError(c, services.ErrSSOUnavailable)
	}

	var body struct {
		Code string `json:"code"`
	}
	if err := decodeCollaborationBody(c, &body); err != nil {
		return managementSSOError(c, services.ErrSSOInvalid)
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 20*time.Second)
	defer cancel()
	var tokens *utils.TenantTokenDetails
	result, err := managementSSOService().Complete(ctx, c.Cookies(utils.SSOCookieName("completion")), c.Cookies(utils.SSOCookieName("browser")), body.Code, func(tx context.Context, user *models.User, tenant models.Tenant, roles []string, e models.ManagementAuthEvidence) error {
		var err error
		tokens, err = utils.GenerateTenantTokens(user.ID.Hex(), user.Email, tenant.ID.Hex(), "", roles, string(models.RoleScopeTenant), e)
		if err != nil {
			return err
		}
		return startManagementSessionInDatabase(tx, collaborationDatabase(), tokens)
	})
	if err != nil {
		return managementSSOError(c, err)
	}
	if tokens != nil {
		utils.SetAuthCookies(c, utils.TokenScopeTenant, tenantCookieTokens(tokens))
	}
	utils.ClearSSOCookie(c, "completion")
	utils.ClearSSOCookie(c, "browser")
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Company sign-in completed", Data: result})
}
