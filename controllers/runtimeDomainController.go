package controllers

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
)

var nativeDomainRoutingService atomic.Pointer[services.DomainRoutingService]

func ConfigureDomainRoutingService(s *services.DomainRoutingService) {
	nativeDomainRoutingService.Store(s)
}
func runtimeDomainError(c *fiber.Ctx, err error) error {
	status, code, message := 503, "domain_unavailable", "Domain routing is temporarily unavailable"
	if errors.Is(err, services.ErrDomainRuntimeUnauthorized) {
		status, code, message = 401, "domain_runtime_unauthorized", "Invalid runtime routing credential"
	}
	if errors.Is(err, repositories.ErrDomainNotFound) {
		status, code, message = 404, "domain_not_found", "Unknown or inactive hostname"
	}
	c.Set("Cache-Control", "no-store")
	return c.Status(status).JSON(responses.GeneralResponse{Status: status, Message: message, Data: &fiber.Map{"code": code}})
}
func runtimeDomainRequest(c *fiber.Ctx, project bool) error {
	c.Set("Cache-Control", "no-store")
	s := nativeDomainRoutingService.Load()
	if s == nil {
		return runtimeDomainError(c, services.ErrDomainUnavailable)
	}
	scheme, token, ok := strings.Cut(c.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return runtimeDomainError(c, services.ErrDomainRuntimeUnauthorized)
	}
	principal, err := s.Authenticate(token)
	if err != nil {
		return runtimeDomainError(c, err)
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 900*time.Millisecond)
	defer cancel()
	var result *models.DomainRouting
	if project {
		result, err = s.ResolveProjectDomainRouting(ctx, principal, c.Query("projectSlug"), c.Query("tenantSlug"))
	} else {
		result, err = s.ResolveDomainRouting(ctx, principal, c.Query("hostname"))
	}
	if err != nil {
		return runtimeDomainError(c, err)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Domain routing resolved", Data: result})
}
func ResolveRuntimeDomain(c *fiber.Ctx) error         { return runtimeDomainRequest(c, false) }
func ResolveRuntimeProjectDomains(c *fiber.Ctx) error { return runtimeDomainRequest(c, true) }
