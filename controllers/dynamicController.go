package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/observability"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
)

func parseSelectionLimit(raw string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	limit, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || limit < 1 || limit > 100 {
		return 0, fmt.Errorf("limit must be an integer between 1 and 100")
	}
	return limit, nil
}

func parseSelectionDataFields(raw string) []string {
	seen := map[string]bool{}
	fields := []string{}
	for _, value := range strings.Split(raw, ",") {
		field := strings.TrimSpace(value)
		if field == "" || seen[field] {
			continue
		}
		seen[field] = true
		fields = append(fields, field)
	}
	return fields
}

// getProjectContext extracts tenantID and projectID from fiber context
// Returns an error if either is missing
func getProjectContext(c *fiber.Ctx) (tenantID, projectID string, err error) {
	// Use the new utility that extracts from URL slugs (or falls back to query/locals)
	tenantID, projectID, err = utils.GetTenantAndProjectContext(c)
	if err != nil {
		return "", "", err
	}

	if tenantID == "" || projectID == "" {
		return "", "", fmt.Errorf("missing tenant or project context - ensure you are authenticated and have switched to a project")
	}

	return tenantID, projectID, nil
}

func dynamicAccessIdentity(c *fiber.Ctx) services.AccessIdentityInput {
	userID, _ := c.Locals("userID").(string)
	userRole, _ := c.Locals("userRole").(string)
	roles, _ := c.Locals("roles").([]string)
	roles = append([]string(nil), roles...)
	if len(roles) == 0 && userRole != "" {
		roles = []string{userRole}
	}
	auditUser := utils.GetUserFromContext(c)
	if auditUser != nil {
		auditUser.Roles = append([]string(nil), roles...)
	}
	return services.AccessIdentityInput{
		IdentityKind: services.AccessIdentityCaller,
		UserID:       userID,
		UserRole:     userRole,
		UserRoles:    roles,
		AuditUser:    auditUser,
	}
}

func beginDynamicIdempotency(ctx context.Context, c *fiber.Ctx, tenantID, projectID, userID string) (string, bool, error) {
	key := utils.BuildIdempotencyRedisKey(tenantID, projectID, userID, c)
	if key == "" {
		return "", true, nil
	}
	requestHash := utils.BuildIdempotencyRequestHash(c)
	c.Locals("idempotencyRequestHash", requestHash)

	begin, err := utils.BeginIdempotentRequest(ctx, key, requestHash)
	if err != nil {
		if err == utils.ErrIdempotencyRequestMismatch {
			return "", false, utils.SendIdempotencyRequestMismatch(c)
		}
		log.Printf("Idempotency begin failed; continuing without idempotency: %v", err)
		return "", true, nil
	}

	switch begin.Status {
	case utils.IdempotencyCompleted:
		if begin.Result != nil {
			return "", false, c.Status(begin.Result.Status).JSON(begin.Result.Body)
		}
		return "", false, utils.SendIdempotencyInProgress(c)
	case utils.IdempotencyOwned:
		return key, true, nil
	}

	result, err := utils.WaitForIdempotentResult(ctx, key, requestHash)
	if err != nil {
		if err == utils.ErrIdempotencyRequestMismatch {
			return "", false, utils.SendIdempotencyRequestMismatch(c)
		}
		log.Printf("Idempotency result wait failed: %v", err)
		return "", false, utils.SendIdempotencyInProgress(c)
	}
	if result == nil {
		return "", false, utils.SendIdempotencyInProgress(c)
	}

	return "", false, c.Status(result.Status).JSON(result.Body)
}

func sendIdempotentResponse(_ context.Context, c *fiber.Ctx, key string, status int, message string, data interface{}) error {
	body := responses.GeneralResponse{
		Status:  status,
		Message: message,
		Data:    data,
	}
	requestHash, _ := c.Locals("idempotencyRequestHash").(string)

	if key != "" {
		storeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		if err := utils.StoreIdempotentResult(storeCtx, key, utils.IdempotencyResult{
			Status:      status,
			RequestHash: requestHash,
			Body:        body,
		}); err != nil {
			log.Printf("Failed to store idempotency result: %v", err)
		}
	}

	return c.Status(status).JSON(body)
}

func sendDynamicServiceError(ctx context.Context, c *fiber.Ctx, key string, err error, genericMessage string) error {
	normalized := utils.NormalizeErrorResponse(err, genericMessage)
	if normalized.Quiet {
		return nil
	}
	if normalized.Status != http.StatusInternalServerError {
		return sendIdempotentResponse(ctx, c, key, normalized.Status, normalized.Message, nil)
	}

	if serviceErr, ok := err.(*services.ServiceError); ok {
		return sendIdempotentResponse(ctx, c, key, serviceErr.Status, serviceErr.Message, serviceErr.Data)
	}

	log.Printf("Internal error: %v", err)
	return sendIdempotentResponse(ctx, c, key, normalized.Status, normalized.Message, nil)
}

func sendDynamicError(c *fiber.Ctx, err error, genericMessage string) error {
	normalized := utils.NormalizeErrorResponse(err, genericMessage)
	if normalized.Quiet {
		return nil
	}
	var serviceErr *services.ServiceError
	hasServiceError := errors.As(err, &serviceErr)
	if normalized.Status != http.StatusInternalServerError {
		data := interface{}(nil)
		message := normalized.Message
		if hasServiceError {
			message = serviceErr.Message
			data = serviceErr.Data
			if data == nil && serviceErr.Err != nil {
				data = fiber.Map{"error": serviceErr.Err.Error()}
			}
		}
		observability.Warn(c, "dynamic request completed with handled error",
			slog.Int("status_code", normalized.Status),
			slog.String("message", message),
			slog.String(observability.FieldError, err.Error()),
		)
		return c.Status(normalized.Status).JSON(responses.GeneralResponse{
			Status: normalized.Status, Message: message, Data: data,
		})
	}

	if hasServiceError {
		data := serviceErr.Data
		if data == nil && serviceErr.Err != nil {
			data = fiber.Map{"error": serviceErr.Err.Error()}
		}
		observability.Error(c, "dynamic request completed with error", err,
			slog.Int("status_code", serviceErr.Status),
			slog.String("message", serviceErr.Message),
		)
		return c.Status(serviceErr.Status).JSON(responses.GeneralResponse{
			Status:  serviceErr.Status,
			Message: serviceErr.Message,
			Data:    data,
		})
	}

	observability.Error(c, "dynamic request completed with error", err,
		slog.Int("status_code", normalized.Status),
		slog.String("message", normalized.Message),
	)
	return utils.SendErrorResponse(c, err, genericMessage)
}

// create an item for a given collection
func CreateDynamicModelItem(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	userIDStr, _ := c.Locals("userID").(string)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}
	idempotencyKey, shouldContinue, err := beginDynamicIdempotency(ctx, c, tenantID, projectID, userIDStr)
	if !shouldContinue {
		return err
	}

	schemaName := c.Query("schemaName")
	log.Printf("Creating item for schema: %s (tenant: %s, project: %s)", schemaName, tenantID, projectID)

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	itemMap, err := dynamicService.CreateDynamicItem(ctx, services.CreateDynamicItemInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              schemaName,
		Container:           container,
		FiberCtx:            c,
	})
	if err != nil {
		return sendDynamicServiceError(ctx, c, idempotencyKey, err, "Failed to save item.")
	}

	log.Printf("Item successfully created for schema: %s", schemaName)
	return sendIdempotentResponse(ctx, c, idempotencyKey, http.StatusCreated, "Item successfully created.", itemMap)
}
func CreateMultipleDynamicModelItem(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	userIDStr, _ := c.Locals("userID").(string)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}
	idempotencyKey, shouldContinue, err := beginDynamicIdempotency(ctx, c, tenantID, projectID, userIDStr)
	if !shouldContinue {
		return err
	}

	schemaName := c.Query("schemaName")
	log.Printf("Creating multiple items for schema: %s (tenant: %s, project: %s)", schemaName, tenantID, projectID)

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	result, err := dynamicService.CreateMultipleDynamicItems(ctx, services.CreateMultipleDynamicItemsInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              schemaName,
		Container:           container,
		FiberCtx:            c,
	})
	if err != nil {
		return sendDynamicServiceError(ctx, c, idempotencyKey, err, "Failed to insert multiple items.")
	}

	log.Printf("Multiple items successfully created for schema: %s", schemaName)
	return sendIdempotentResponse(ctx, c, idempotencyKey, http.StatusCreated, "Multiple items successfully created.", result)
}

// GetAllDynamicModelItems fetches all items for a given collection and performs population if needed.
func GetAllDynamicModelItems(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	items, err := dynamicService.GetAllDynamicItems(ctx, services.GetAllDynamicItemsInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              c.Query("schemaName"),
		Container:           container,
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to fetch items")
	}

	return c.JSON(items)
}

// GetItemsForSelection retrieves items with only _id and the specified fieldName for a schema
func GetItemsForSelection(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	schemaName := c.Query("schemaName")
	fieldName := c.Query("fieldName")
	valueField := c.Query("valueField")
	dataFields := parseSelectionDataFields(c.Query("dataFields"))
	limit, err := parseSelectionLimit(c.Query("limit"))
	if err != nil {
		return sendDynamicError(c, &services.ServiceError{Status: http.StatusBadRequest, Message: err.Error()}, "Invalid selection limit")
	}
	filter := map[string]interface{}{}
	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}
	if container == nil && schemaName != "" {
		container, err = utils.GetContainerModel(tenantID, projectID, schemaName)
		if err != nil {
			return sendDynamicError(c, err, "Failed to load schema configuration")
		}
	}
	if container != nil {
		filter, err = utils.BuildSelectionFilterFromQuery(c, container)
		if err != nil {
			return sendDynamicError(c, err, "Invalid selection filters")
		}
	}

	dynamicService := services.NewDynamicService()
	items, err := dynamicService.GetItemsForSelection(ctx, services.GetItemsForSelectionInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              schemaName,
		FieldName:           fieldName,
		ValueField:          valueField,
		DataFields:          dataFields,
		Limit:               limit,
		Filter:              filter,
		Container:           container,
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to fetch items")
	}

	return c.JSON(items)
}

// TODO: performance will be improved by adding a field in the container as usedSchemas (which will be updated when the new schema added with objectId of the currentSchema) and instead of getting all containers we will only check the neccessary containers and if the usedSchemas are empty we will not waste time with getting all containers

// delete an item from the collection
func DeleteDynamicModelItem(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	userIDStr, _ := c.Locals("userID").(string)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}
	idempotencyKey, shouldContinue, err := beginDynamicIdempotency(ctx, c, tenantID, projectID, userIDStr)
	if !shouldContinue {
		return err
	}

	schemaName := c.Query("schemaName")
	log.Printf("Deleting item for schema: %s (tenant: %s, project: %s)", schemaName, tenantID, projectID)

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	responseItem, err := dynamicService.DeleteDynamicItem(ctx, services.DeleteDynamicItemInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              schemaName,
		ID:                  c.Params("id"),
		Container:           container,
	})
	if err != nil {
		return sendDynamicServiceError(ctx, c, idempotencyKey, err, "Failed to delete the item from the specified collection.")
	}

	log.Printf("Item successfully deleted for schema: %s", schemaName)
	return sendIdempotentResponse(ctx, c, idempotencyKey, http.StatusOK, "Item successfully deleted from the specified collection.", responseItem)
}

func DeleteMultipleDynamicModelItem(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	userIDStr, _ := c.Locals("userID").(string)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}
	idempotencyKey, shouldContinue, err := beginDynamicIdempotency(ctx, c, tenantID, projectID, userIDStr)
	if !shouldContinue {
		return err
	}

	schemaName := c.Query("schemaName")
	log.Printf("Deleting multiple items for schema: %s (tenant: %s, project: %s)", schemaName, tenantID, projectID)

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	responseData, err := dynamicService.DeleteMultipleDynamicItems(ctx, services.DeleteMultipleDynamicItemsInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              schemaName,
		Container:           container,
		FiberCtx:            c,
	})
	if err != nil {
		return sendDynamicServiceError(ctx, c, idempotencyKey, err, "Failed to parse request body")
	}

	log.Printf("Multiple deletion process completed for schema: %s", schemaName)
	return sendIdempotentResponse(ctx, c, idempotencyKey, http.StatusOK, "Multiple deletion process completed", responseData)
}

// update an item in the collection
func UpdateDynamicModelItem(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, services.DynamicItemUpdateTimeout)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	userIDStr, _ := c.Locals("userID").(string)
	log.Printf("DEBUG: userID from Locals: '%s'", userIDStr)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}
	idempotencyKey, shouldContinue, err := beginDynamicIdempotency(ctx, c, tenantID, projectID, userIDStr)
	if !shouldContinue {
		return err
	}

	schemaName := c.Query("schemaName")
	log.Printf("Updating item for schema: %s (tenant: %s, project: %s)", schemaName, tenantID, projectID)

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	responseItem, err := dynamicService.UpdateDynamicItem(ctx, services.UpdateDynamicItemInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              schemaName,
		ID:                  c.Params("id"),
		Container:           container,
		FiberCtx:            c,
	})
	if err != nil {
		return sendDynamicServiceError(ctx, c, idempotencyKey, err, "Failed to update item")
	}

	log.Printf("Item successfully updated for schema: %s", schemaName)
	return sendIdempotentResponse(ctx, c, idempotencyKey, http.StatusOK, "Item successfully updated", responseItem)
}
func UpdateMultipleDynamicModelItem(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	userIDStr, _ := c.Locals("userID").(string)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}
	idempotencyKey, shouldContinue, err := beginDynamicIdempotency(ctx, c, tenantID, projectID, userIDStr)
	if !shouldContinue {
		return err
	}

	schemaName := c.Query("schemaName")
	log.Printf("Updating multiple items for schema: %s (tenant: %s, project: %s)", schemaName, tenantID, projectID)

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	responseData, err := dynamicService.UpdateMultipleDynamicItems(ctx, services.UpdateMultipleDynamicItemsInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              schemaName,
		Container:           container,
		FiberCtx:            c,
	})
	if err != nil {
		return sendDynamicServiceError(ctx, c, idempotencyKey, err, "Failed to parse request body")
	}

	log.Printf("Multiple items update completed for schema: %s", schemaName)
	return sendIdempotentResponse(ctx, c, idempotencyKey, http.StatusOK, "Multiple items update completed", responseData)
}

func GetDynamicModelItem(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	result, err := dynamicService.GetDynamicItem(ctx, services.GetDynamicItemInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              c.Query("schemaName"),
		ID:                  c.Params("id"),
		Container:           container,
	})
	if err != nil {
		return sendDynamicError(c, err, "Item not found")
	}

	if result.FromCache {
		source := "cache"
		return utils.SendResponse(c, http.StatusOK, "Item found", fiber.Map{
			"item":   result.Item,
			"source": &source,
		})
	}

	return c.JSON(result.Item)
}

// handleSearch for a given collection
func HandleSearchDynamicModelItem(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	params, err := dynamicService.ParseSearchParams(c)
	if err != nil {
		if strings.HasPrefix(err.Error(), "invalid sort params") {
			return utils.SendErrorResponse(c, err, "invalid sort params")
		}
		return utils.SendErrorResponse(c, err, "invalid pagination params")
	}

	result, err := dynamicService.SearchDynamicItems(ctx, services.SearchDynamicItemsInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              c.Query("schemaName"),
		SearchKey:           params.SearchKey,
		Sort:                params.Sort,
		Pager:               params.Pager,
		Container:           container,
	})
	if err != nil {
		return sendDynamicError(c, err, "query failed")
	}

	return c.JSON(result)
}

// HandleFilterDynamicModelItem filters items for a given collection using dynamic query parameters.
func HandleFilterDynamicModelItem(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}
	if container == nil {
		container, err = utils.FetchContainerModel(c)
		if err != nil {
			if err == utils.ErrNoSchemaName {
				return utils.SendResponse(c, fiber.StatusBadRequest, err.Error(), nil)
			}
			return utils.SendErrorResponse(c, err, "Failed to load container model")
		}
	}

	dynamicService := services.NewDynamicService()
	params, err := dynamicService.ParseFilterParams(c, container)
	if err != nil {
		if strings.HasPrefix(err.Error(), "invalid filter parameter") {
			return utils.SendErrorResponse(c, err, "Invalid filter parameter")
		}
		if strings.HasPrefix(err.Error(), "invalid sort parameters") {
			return utils.SendErrorResponse(c, err, "Invalid sort parameters")
		}
		return utils.SendErrorResponse(c, err, "Invalid pagination parameters")
	}

	result, err := dynamicService.FilterDynamicItems(ctx, services.FilterDynamicItemsInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              container.SchemaName,
		Filter:              params.Filter,
		SearchKey:           params.SearchKey,
		Sort:                params.Sort,
		Pager:               params.Pager,
		Container:           container,
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to fetch filtered items")
	}

	return c.JSON(result)
}

// get all item for given collection
func GetPipeline(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	params := dynamicService.ParsePipelineParams(c)
	log.Printf("Fetching pipeline for schema: %s with pipeline name: %s (tenant: %s, project: %s)", params.SchemaName, params.PipelineName, tenantID, projectID)

	items, err := dynamicService.GetPipeline(ctx, services.GetPipelineInput{
		TenantID:     tenantID,
		ProjectID:    projectID,
		Schema:       params.SchemaName,
		PipelineName: params.PipelineName,
		CurrentQuery: params.CurrentQuery,
		Container:    container,
		PrepareStage: func(pipelineJSON string) string {
			pipelineJSON = utils.ReplacePlaceholdersWithQueryParams(pipelineJSON, c)
			return utils.ReplacePlaceholdersWithProjectContext(pipelineJSON, tenantID, projectID)
		},
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to execute dynamic pipeline")
	}

	return c.JSON(items)
}

// GetAllDynamicModelItemsWithPagination gets items from a collection with pagination.
func GetAllDynamicModelItemsWithPagination(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	container, err := utils.FetchContainerModel(c)
	if err != nil {
		if err == utils.ErrNoSchemaName {
			return utils.SendResponse(c, fiber.StatusBadRequest, err.Error(), nil)
		}
		return utils.SendErrorResponse(c, err, "Failed to load container model")
	}

	dynamicService := services.NewDynamicService()
	params, err := dynamicService.ParsePaginatedItemsParams(c, container)
	if err != nil {
		if strings.HasPrefix(err.Error(), "invalid filter parameter") {
			return utils.SendErrorResponse(c, err, "Invalid filter parameter")
		}
		if strings.HasPrefix(err.Error(), "invalid sort parameters") {
			return utils.SendErrorResponse(c, err, "Invalid sort parameters")
		}
		return utils.SendErrorResponse(c, err, "Invalid pagination parameters")
	}

	result, err := dynamicService.GetAllDynamicItemsWithPagination(ctx, services.GetPaginatedDynamicItemsInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              container.SchemaName,
		QueryString:         params.QueryString,
		Filter:              params.Filter,
		SearchKey:           params.SearchKey,
		Sort:                params.Sort,
		Pager:               params.Pager,
		Container:           container,
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to fetch items")
	}

	return c.JSON(result)
}

func GetTableSource(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 30*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	container, err := utils.FetchContainerModel(c)
	if err != nil {
		if err == utils.ErrNoSchemaName {
			return utils.SendResponse(c, fiber.StatusBadRequest, err.Error(), nil)
		}
		return utils.SendErrorResponse(c, err, "Failed to load container model")
	}

	dynamicService := services.NewDynamicService()
	params, err := dynamicService.ParsePaginatedItemsParams(c, container)
	if err != nil {
		if strings.HasPrefix(err.Error(), "invalid filter parameter") {
			return utils.SendErrorResponse(c, err, "Invalid filter parameter")
		}
		if strings.HasPrefix(err.Error(), "invalid sort parameters") {
			return utils.SendErrorResponse(c, err, "Invalid sort parameters")
		}
		return utils.SendErrorResponse(c, err, "Invalid pagination parameters")
	}

	result, err := dynamicService.GetTableSource(ctx, services.GetTableSourceInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		SourceType:          c.Query("sourceType", string(models.BindingKindSchema)),
		Schema:              container.SchemaName,
		PipelineName:        c.Query("pipelineName"),
		WorkflowName:        c.Query("workflowName"),
		QueryString:         params.QueryString,
		Filter:              params.Filter,
		SearchKey:           params.SearchKey,
		Sort:                params.Sort,
		Pager:               params.Pager,
		Fields:              tableSourceFields(c),
		Params:              tableSourceParams(c),
		Container:           container,
		PrepareStage: func(pipelineJSON string) string {
			pipelineJSON = utils.ReplacePlaceholdersWithQueryParams(pipelineJSON, c)
			return utils.ReplacePlaceholdersWithProjectContext(pipelineJSON, tenantID, projectID)
		},
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to fetch table source")
	}

	return c.JSON(result)
}

func tableSourceParams(c *fiber.Ctx) map[string]interface{} {
	skip := map[string]struct{}{
		"schemaName":   {},
		"sourceType":   {},
		"pipelineName": {},
		"workflowName": {},
		"page":         {},
		"limit":        {},
		"sort":         {},
		"asc":          {},
		"search":       {},
		"fields":       {},
	}

	params := map[string]interface{}{}
	for key, value := range c.Queries() {
		if _, ok := skip[key]; ok {
			continue
		}
		params[key] = value
	}
	return params
}

func tableSourceFields(c *fiber.Ctx) []string {
	raw := c.Query("fields")
	if strings.TrimSpace(raw) == "" {
		return nil
	}

	parts := strings.Split(raw, ",")
	fields := make([]string, 0, len(parts))
	seen := map[string]struct{}{}
	for _, part := range parts {
		field := strings.TrimSpace(part)
		if field == "" {
			continue
		}
		if _, ok := seen[field]; ok {
			continue
		}
		seen[field] = struct{}{}
		fields = append(fields, field)
	}
	return fields
}

// executeDynamicCode executes dynamic code from a request.
// Disabled: dynamic functions are paused; retained for a future implementation.
//
//	func ExecuteDynamicCode(c *fiber.Ctx) error {
//		ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
//		defer cancel()
//
//		tenantID, projectID, err := getProjectContext(c)
//		if err != nil {
//			return utils.SendErrorResponse(c, err, err.Error())
//		}
//
//		schemaName := c.Query("schemaName")
//		functionName := c.Query("functionName")
//		var container *models.ContainerModel
//		if storedContainer := c.Locals("containerModel"); storedContainer != nil {
//			container, _ = storedContainer.(*models.ContainerModel)
//		}
//
//		dynamicService := services.NewDynamicService()
//		result, err := dynamicService.ExecuteDynamicCode(ctx, services.ExecuteDynamicCodeInput{
//			TenantID:     tenantID,
//			ProjectID:    projectID,
//			Schema:       schemaName,
//			FunctionName: functionName,
//			CurrentQuery: c.OriginalURL(),
//			Container:    container,
//			FiberCtx:     c,
//		})
//		if err != nil {
//			return sendDynamicError(c, err, "Failed to execute function")
//		}
//
//		return c.Status(fiber.StatusOK).JSON(responses.GeneralResponse{
//			Status:  http.StatusOK,
//			Message: result.Message,
//			Data:    result.Data,
//			Source:  utils.PointerToString(result.Source),
//		})
//	}
func TestPipeline(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	schemaName := c.Query("schemaName")
	dynamicService := services.NewDynamicService()
	requestBody, err := dynamicService.ParseTestPipeline(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, "Invalid request body")
	}

	userRole, _ := c.Locals("userRole").(string)
	items, err := dynamicService.TestPipeline(ctx, services.TestPipelineInput{
		TenantID:      tenantID,
		ProjectID:     projectID,
		Schema:        schemaName,
		UserRole:      userRole,
		PipelineStage: requestBody.PipelineStage,
		PrepareStage: func(pipelineJSON string) string {
			pipelineJSON = utils.ReplacePlaceholdersWithQueryParams(pipelineJSON, c)
			return utils.ReplacePlaceholdersWithProjectContext(pipelineJSON, tenantID, projectID)
		},
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to execute test pipeline")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"status":  fiber.StatusOK,
		"message": "Test pipeline executed and filtered successfully",
		"data":    items,
	})
}

// TODO:redis generate key and delete key will added into this function and then the route will be added and tested again
func ExecuteDynamicAPI(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 10*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	schemaName := c.Query("schemaName")
	apiName := c.Query("apiName")
	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	dynamicService := services.NewDynamicService()
	requestBody, err := dynamicService.ParseDynamicAPIRequest(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, "Invalid request body")
	}

	result, err := dynamicService.ExecuteDynamicAPI(ctx, services.ExecuteDynamicAPIInput{
		TenantID:  tenantID,
		ProjectID: projectID,
		Schema:    schemaName,
		APIName:   apiName,
		Body:      requestBody,
		Container: container,
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to execute API call")
	}

	return c.Status(fiber.StatusOK).JSON(responses.GeneralResponse{
		Status:  http.StatusOK,
		Message: result.Message,
		Data:    result.Data,
		Source:  utils.PointerToString(result.Source),
	})
}

func ExecuteWorkflow(c *fiber.Ctx) error {
	ctx, cancel := workflowRequestContext(c.UserContext())
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	schemaName := c.Query("schemaName")
	workflowName := c.Params("workflowName")
	if workflowName == "" {
		workflowName = c.Query("workflowName")
	}

	queryParams := map[string]interface{}{}
	c.Context().QueryArgs().VisitAll(func(keyBytes, valueBytes []byte) {
		key := string(keyBytes)
		if key == "schemaName" || key == "workflowName" {
			return
		}
		value := string(valueBytes)
		if existing, ok := queryParams[key]; ok {
			switch typed := existing.(type) {
			case []interface{}:
				queryParams[key] = append(typed, value)
			default:
				queryParams[key] = []interface{}{typed, value}
			}
			return
		}
		queryParams[key] = value
	})

	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	record, oldRecord, stepOutputs, err := parseWorkflowRequestBody(c.Body())
	if err != nil {
		return utils.SendErrorResponse(c, err, "Invalid request body")
	}
	formConfigRef, err := parseWorkflowFormConfigReference(c.Body())
	if err != nil {
		return utils.SendErrorResponse(c, err, "Invalid form configuration reference")
	}

	dynamicService := services.NewDynamicService()
	result, err := dynamicService.ExecuteWorkflow(ctx, services.ExecuteWorkflowInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Schema:              schemaName,
		WorkflowName:        workflowName,
		Record:              record,
		Query:               queryParams,
		OldRecord:           oldRecord,
		StepOutputs:         stepOutputs,
		Container:           container,
		FormConfigRef:       formConfigRef,
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to execute workflow")
	}

	return c.Status(fiber.StatusOK).JSON(responses.GeneralResponse{
		Status:  http.StatusOK,
		Message: result.Message,
		Data:    result.Data,
		Source:  utils.PointerToString(result.Source),
	})
}

func workflowRequestContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, 300*time.Second)
}

func parseWorkflowFormConfigReference(body []byte) (*services.FormConfigReference, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, nil
	}
	// Bulk workflow bodies contain records directly, with no envelope metadata.
	if trimmed[0] == '[' {
		var items []json.RawMessage
		return nil, json.Unmarshal(body, &items)
	}
	var envelope struct {
		FormConfigRef *services.FormConfigReference `json:"formConfigRef"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	if envelope.FormConfigRef == nil {
		return nil, nil
	}
	if envelope.FormConfigRef.PageID == "" || envelope.FormConfigRef.ComponentID == "" {
		return nil, fmt.Errorf("formConfigRef requires pageId and componentId")
	}
	return envelope.FormConfigRef, nil
}

func parseWorkflowRequestBody(body []byte) (map[string]interface{}, map[string]interface{}, map[string]interface{}, error) {
	if len(strings.TrimSpace(string(body))) == 0 {
		return map[string]interface{}{}, map[string]interface{}{}, map[string]interface{}{}, nil
	}

	var decoded interface{}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, nil, nil, err
	}

	switch typed := decoded.(type) {
	case map[string]interface{}:
		record := typed
		if nested, ok := typed["record"].(map[string]interface{}); ok {
			record = nested
		}
		delete(record, "formConfigRef")
		ensureWorkflowProductIDs(record)
		oldRecord := map[string]interface{}{}
		if nested, ok := typed["oldRecord"].(map[string]interface{}); ok {
			oldRecord = nested
		}
		stepOutputs := map[string]interface{}{}
		if nested, ok := typed["stepOutputs"].(map[string]interface{}); ok {
			stepOutputs = nested
		}
		return record, oldRecord, stepOutputs, nil
	case []interface{}:
		return map[string]interface{}{
			"items":      typed,
			"productIds": workflowProductIDsFromItems(typed),
		}, map[string]interface{}{}, map[string]interface{}{}, nil
	default:
		return nil, nil, nil, fmt.Errorf("workflow request body must be an object or array")
	}
}

func ensureWorkflowProductIDs(record map[string]interface{}) {
	if record == nil {
		return
	}
	if _, exists := record["productIds"]; exists {
		return
	}
	items, ok := record["items"].([]interface{})
	if !ok {
		return
	}
	record["productIds"] = workflowProductIDsFromItems(items)
}

func workflowProductIDsFromItems(items []interface{}) []interface{} {
	productIDs := make([]interface{}, 0, len(items))
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]interface{})
		if !ok {
			continue
		}
		if productID, ok := item["productId"]; ok && productID != nil && productID != "" {
			productIDs = append(productIDs, productID)
		}
	}
	return productIDs
}

// ExportDynamicModelItems exports items to an Excel file based on selected fields and filters.
func ExportDynamicModelItems(c *fiber.Ctx) error {
	ctx, cancel := utils.RequestContextWithTimeout(c, 30*time.Second)
	defer cancel()

	tenantID, projectID, err := getProjectContext(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, err.Error())
	}

	dynamicService := services.NewDynamicService()
	req, err := dynamicService.ParseExportRequest(c)
	if err != nil {
		return utils.SendErrorResponse(c, err, "Failed to parse request body")
	}
	var container *models.ContainerModel
	if storedContainer := c.Locals("containerModel"); storedContainer != nil {
		container, _ = storedContainer.(*models.ContainerModel)
	}

	result, err := dynamicService.ExportDynamicItems(ctx, services.ExportDynamicItemsInput{
		AccessIdentityInput: dynamicAccessIdentity(c),
		TenantID:            tenantID,
		ProjectID:           projectID,
		Request:             req,
		Container:           container,
	})
	if err != nil {
		return sendDynamicError(c, err, "Failed to export items")
	}

	c.Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", result.FileName))

	return c.Send(result.Content)
}
