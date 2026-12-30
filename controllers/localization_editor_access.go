package controllers

import (
	"errors"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/mongo"
)

const editableTranslationResourcesKey = "editableTranslationResources"

type containerModelLoader func(tenantID, projectID, schemaName string) (*models.ContainerModel, error)

// mayUpdateContainerRecords mirrors the check a record update goes through. Rules
// that depend on the single record cannot be decided here, so they are refused.
func mayUpdateContainerRecords(container *models.ContainerModel, role string) bool {
	if container == nil {
		return false
	}
	route := container.Routes.UpdateDynamicModelItem
	if !route.IsActive || route.Access != nil {
		return false
	}
	if !route.IsAuthorized {
		return true
	}
	return containsLocale(route.AuthorizeRole, role)
}

// RequireTranslationEditor lets a project account translate only the website
// records it may already edit. It must run after ProjectAuthentication.
//
// Everyone else gets 404, as when these routes were not registered: the website
// reads that as "translations are kept by project managers" and carries on.
func RequireTranslationEditor(c *fiber.Ctx) error {
	return requireTranslationEditor(utils.GetContainerModel)(c)
}

func requireTranslationEditor(load containerModelLoader) fiber.Handler {
	return func(c *fiber.Ctx) error {
		tenantID, _ := c.Locals("tenantID").(string)
		projectID, _ := c.Locals("projectID").(string)
		role, _ := c.Locals("userRole").(string)
		editable := map[string]bool{}
		for _, resourceType := range services.OzmishowLocalizationCollections() {
			container, err := load(tenantID, projectID, resourceType)
			if errors.Is(err, mongo.ErrNoDocuments) {
				continue
			}
			if err != nil {
				return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to check translation access"})
			}
			if mayUpdateContainerRecords(container, role) {
				editable[resourceType] = true
			}
		}
		if len(editable) == 0 {
			return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "Translations are not available to this account"})
		}
		c.Locals(editableTranslationResourcesKey, editable)
		return c.Next()
	}
}

func editableTranslationResources(c *fiber.Ctx) map[string]bool {
	editable, _ := c.Locals(editableTranslationResourcesKey).(map[string]bool)
	return editable
}

func editableTranslationEntries(entries []models.TranslationEntry, editable map[string]bool) []models.TranslationEntry {
	allowed := make([]models.TranslationEntry, 0, len(entries))
	for _, entry := range entries {
		if editable[entry.ResourceType] {
			allowed = append(allowed, entry)
		}
	}
	return allowed
}
