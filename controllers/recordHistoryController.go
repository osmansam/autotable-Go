package controllers

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/mongo"
)

var recordHistoryCollection = func(tenantID, projectID string) *mongo.Collection {
	return utils.GetProjectCollection(tenantID, projectID, "audit_logs")
}

func GetRecordHistory(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	page, err := strconv.Atoi(c.Query("page", "1"))
	if err != nil {
		return invalidHistoryRequest(c)
	}
	limit, err := strconv.Atoi(c.Query("limit", "20"))
	if err != nil {
		return invalidHistoryRequest(c)
	}
	if page < 1 || page > 100000 || limit < 1 || limit > 100 {
		return invalidHistoryRequest(c)
	}
	tenantID, _ := c.Locals("tenantID").(string)
	projectID, _ := c.Locals("projectID").(string)
	if tenantID == "" || projectID == "" {
		return c.Status(403).JSON(responses.GeneralResponse{Status: 403, Message: "Project management context required"})
	}
	ctx, cancel := context.WithTimeout(c.UserContext(), 10*time.Second)
	defer cancel()
	tenant, err := services.LoadActiveTenant(ctx, collaborationDatabase(), tenantID)
	if err != nil {
		return c.Status(503).JSON(responses.GeneralResponse{Status: 503, Message: "Record history is temporarily unavailable"})
	}
	plan := models.PlanFor(tenant.Plan)
	if plan.HistoryDays == 0 {
		return planUpgradeRequired(c)
	}
	repo := repositories.NewRecordHistoryRepository(recordHistoryCollection(tenantID, projectID))
	result, err := services.NewRecordHistoryService(repo).List(ctx, services.RecordHistoryQuery{TenantID: tenantID, ProjectID: projectID, Schema: c.Params("schemaName"), RecordID: c.Params("documentId"), Page: page, Limit: limit, Since: historySince(plan)})
	if errors.Is(err, services.ErrInvalidRecordHistoryRequest) {
		return invalidHistoryRequest(c)
	}
	if err != nil {
		return c.Status(503).JSON(responses.GeneralResponse{Status: 503, Message: "Record history is temporarily unavailable"})
	}
	result.HistoryDays = plan.HistoryDays
	return c.JSON(result)
}

func historySince(plan models.Plan) time.Time {
	return time.Now().AddDate(0, 0, -plan.HistoryDays)
}

func planUpgradeRequired(c *fiber.Ctx) error {
	return c.Status(403).JSON(responses.GeneralResponse{Status: 403, Message: "Your workspace plan does not include this feature. Upgrade to use it.", Data: fiber.Map{"code": "plan_upgrade_required"}})
}

func invalidHistoryRequest(c *fiber.Ctx) error {
	return c.Status(400).JSON(responses.GeneralResponse{Status: 400, Message: "Supply a valid record ID, schema, page and limit (1–100)"})
}
