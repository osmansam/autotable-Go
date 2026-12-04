package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
)

var nativeProjectDomainService atomic.Pointer[services.ProjectDomainService]

func ConfigureProjectDomainService(service *services.ProjectDomainService) {
	nativeProjectDomainService.Store(service)
}
func decodeDomainBody(c *fiber.Ctx, value interface{}) error {
	d := json.NewDecoder(strings.NewReader(string(c.Body())))
	d.DisallowUnknownFields()
	if d.Decode(value) != nil {
		return services.ErrDomainInvalid
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return services.ErrDomainInvalid
	}
	return nil
}
func domainManagementError(c *fiber.Ctx, err error) error {
	status, code, message := 503, "domain_unavailable", "Domain management is temporarily unavailable"
	var limited *repositories.DomainRateLimitError
	switch {
	case errors.Is(err, services.ErrManagementForbidden):
		status, code, message = 403, "domain_forbidden", "Project administrator permission is required"
	case errors.Is(err, services.ErrDomainInvalid):
		status, code, message = 400, "domain_invalid", "Enter a valid hostname and domain request"
	case errors.Is(err, repositories.ErrDomainNotFound):
		status, code, message = 404, "domain_not_found", "Project domain not found"
	case errors.Is(err, repositories.ErrDomainConflict):
		status, code, message = 409, "domain_conflict", "This hostname is unavailable"
	case errors.Is(err, repositories.ErrDomainQuota):
		status, code, message = 409, "domain_quota_exceeded", "Domain allowance or pending domain limit reached"
	case errors.Is(err, repositories.ErrDomainVersion), errors.Is(err, repositories.ErrDomainBusy):
		status, code, message = 409, "domain_state_changed", "Domain state changed; refresh and retry"
	case errors.Is(err, repositories.ErrDomainQuarantined):
		status, code, message = 409, "domain_quarantined", "This domain needs support reconciliation"
	case errors.As(err, &limited):
		status, code, message = 429, "domain_rate_limited", "Please wait before trying this domain operation again"
		seconds := int(math.Ceil(limited.RetryAfter.Seconds()))
		if seconds < 1 {
			seconds = 1
		}
		c.Set("Retry-After", strconv.Itoa(seconds))
	}
	c.Set("Cache-Control", "no-store")
	return c.Status(status).JSON(responses.GeneralResponse{Status: status, Message: message, Data: &fiber.Map{"code": code}})
}
func projectDomainIdentity(c *fiber.Ctx) (models.ManagementAuthorizationSubject, models.ManagementAuthorizationTarget, error) {
	p, ok := middlewares.ManagementPrincipalFromContext(c)
	if !ok || p.Scope != "project" || p.ProjectID == "" {
		return models.ManagementAuthorizationSubject{}, models.ManagementAuthorizationTarget{}, services.ErrManagementForbidden
	}
	return models.ManagementAuthorizationSubject{UserID: p.UserID, TenantID: p.TenantID}, models.ManagementAuthorizationTarget{TenantID: p.TenantID, ProjectID: p.ProjectID}, nil
}
func domainService(c *fiber.Ctx) (*services.ProjectDomainService, bool) {
	c.Set("Cache-Control", "no-store")
	s := nativeProjectDomainService.Load()
	if !s.Enabled() {
		_ = c.SendStatus(404)
		return nil, false
	}
	return s, true
}
func ListProjectDomains(c *fiber.Ctx) error {
	s, ok := domainService(c)
	if !ok {
		return nil
	}
	a, t, err := projectDomainIdentity(c)
	if err != nil {
		return domainManagementError(c, err)
	}
	page, e1 := strconv.Atoi(c.Query("page", "1"))
	limit, e2 := strconv.Atoi(c.Query("limit", "100"))
	if e1 != nil || e2 != nil {
		return domainManagementError(c, services.ErrDomainInvalid)
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 5*time.Second)
	defer cancel()
	result, err := s.List(ctx, a, t, page, limit)
	if err != nil {
		return domainManagementError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Project domains retrieved", Data: result})
}
func CreateProjectDomain(c *fiber.Ctx) error {
	s, ok := domainService(c)
	if !ok {
		return nil
	}
	a, t, err := projectDomainIdentity(c)
	if err != nil {
		return domainManagementError(c, err)
	}
	var body struct {
		Hostname string `json:"hostname"`
	}
	if err = decodeDomainBody(c, &body); err != nil {
		return domainManagementError(c, err)
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 5*time.Second)
	defer cancel()
	result, err := s.Add(ctx, a, t, body.Hostname)
	if err != nil {
		return domainManagementError(c, err)
	}
	return c.Status(202).JSON(responses.GeneralResponse{Status: 202, Message: "Domain connection queued", Data: result})
}
func projectDomainAction(c *fiber.Ctx, action string) error {
	s, ok := domainService(c)
	if !ok {
		return nil
	}
	a, t, err := projectDomainIdentity(c)
	if err != nil {
		return domainManagementError(c, err)
	}
	if len(c.Body()) > 0 {
		if err = decodeDomainBody(c, &struct{}{}); err != nil {
			return domainManagementError(c, err)
		}
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 5*time.Second)
	defer cancel()
	var result *models.ProjectDomain
	status := 202
	message := "Domain operation queued"
	switch action {
	case "verify":
		result, err = s.Verify(ctx, a, t, c.Params("id"))
	case "primary":
		result, err = s.MakePrimary(ctx, a, t, c.Params("id"))
		status = 200
		message = "Primary domain updated"
	case "remove":
		result, err = s.Remove(ctx, a, t, c.Params("id"))
	}
	if err != nil {
		return domainManagementError(c, err)
	}
	return c.Status(status).JSON(responses.GeneralResponse{Status: status, Message: message, Data: result})
}
func VerifyProjectDomain(c *fiber.Ctx) error      { return projectDomainAction(c, "verify") }
func MakePrimaryProjectDomain(c *fiber.Ctx) error { return projectDomainAction(c, "primary") }
func RemoveProjectDomain(c *fiber.Ctx) error      { return projectDomainAction(c, "remove") }
