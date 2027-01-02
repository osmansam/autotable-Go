package controllers

import (
	"context"
	"log"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/internal/planusage"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
)

// GetPlanUsage shows a workspace its plan and how much of it is used. The
// workspace always comes from the session, never from the request.
func GetPlanUsage(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	principal, ok := middlewares.ManagementPrincipalFromContext(c)
	if !ok {
		return c.SendStatus(401)
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 15*time.Second)
	defer cancel()
	db, now := collaborationDatabase(), time.Now()
	tenant, err := services.LoadActiveTenant(ctx, db, principal.TenantID)
	if err != nil {
		log.Printf("plan usage: workspace could not be read: %v", err)
		return planUsageUnavailable(c)
	}
	plan := models.PlanFor(tenant.Plan)
	usage, err := planusage.Measure(ctx, db, tenant.ID, plan.Limits, now)
	if err != nil {
		log.Printf("plan usage: usage could not be measured: %v", err)
		return planUsageUnavailable(c)
	}
	return c.JSON(responses.GeneralResponse{Status: 200, Message: "Plan usage retrieved", Data: fiber.Map{
		"plan": plan, "usage": usage, "monthlyResetAt": planusage.NextMonth(now),
	}})
}

func planUsageUnavailable(c *fiber.Ctx) error {
	return c.Status(503).JSON(responses.GeneralResponse{Status: 503, Message: "Plan usage is temporarily unavailable. Try again soon."})
}
