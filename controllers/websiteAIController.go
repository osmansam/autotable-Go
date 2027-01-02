package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"path"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
	"github.com/osmansam/autotableGo/internal/planusage"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var generateWebsiteContent = services.GenerateWebsiteContent

var countWebsiteAIRequest = func(ctx context.Context, tenantID string) error {
	id, err := primitive.ObjectIDFromHex(tenantID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return planusage.CountWebsiteAI(ctx, collaborationDatabase(), id, time.Now())
}

func websiteAIError(c *fiber.Ctx, status int, message string) error {
	return c.Status(status).JSON(responses.GeneralResponse{Status: status, Message: message})
}

func GenerateWebsiteAI(c *fiber.Ctx) error {
	var request services.WebsiteAIRequest
	if err := json.Unmarshal(c.Body(), &request); err != nil {
		return websiteAIError(c, http.StatusBadRequest, "Invalid request body")
	}
	if err := request.Validate(); err != nil {
		return websiteAIError(c, http.StatusBadRequest, err.Error())
	}
	// Counting only measures usage for now, so a failed count must not stop the request.
	if tenantID, _ := c.Locals("tenantID").(string); tenantID != "" {
		if err := countWebsiteAIRequest(c.Context(), tenantID); err != nil {
			log.Printf("website AI request could not be counted for workspace %s: %v", tenantID, err)
		}
	}
	result, err := generateWebsiteContent(c.Context(), request)
	switch {
	case err == nil:
		return c.JSON(responses.GeneralResponse{Status: http.StatusOK, Data: result})
	case errors.Is(err, services.ErrWebsiteAIBusy):
		return websiteAIError(c, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, services.ErrWebsiteAINotConfigured), errors.Is(err, services.ErrWebsiteAINoCredit):
		return websiteAIError(c, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, services.ErrWebsiteAIIncomplete), errors.Is(err, services.ErrWebsiteAIRefused):
		return websiteAIError(c, http.StatusUnprocessableEntity, err.Error())
	default:
		log.Printf("website AI request failed: %v", err)
		return websiteAIError(c, http.StatusBadGateway, "The AI service did not return a usable answer. Try again")
	}
}

// UploadWebsiteImage stores a website image. The caller saves the returned URL
// in the website's own records, so project branding is left unchanged.
func UploadWebsiteImage(c *fiber.Ctx) error {
	tenantID, _ := c.Locals("tenantID").(string)
	projectID, _ := c.Locals("projectID").(string)
	if tenantID == "" || projectID == "" {
		return websiteAIError(c, http.StatusForbidden, "Project context required")
	}
	_, file, err := openBrandingUpload(c)
	if err != nil {
		return websiteAIError(c, http.StatusBadRequest, "Choose an image to upload")
	}
	defer file.Close()
	validated, err := utils.ValidateBrandingImage(file, utils.DefaultBrandingMaxBytes)
	if err != nil {
		return websiteAIError(c, http.StatusBadRequest, "Use a PNG, JPEG or WebP image under 2 MB and 4096 pixels")
	}
	if _, err := file.Seek(0, 0); err != nil {
		return websiteAIError(c, http.StatusBadRequest, "The image could not be read")
	}
	ctx, cancel := context.WithTimeout(c.Context(), 30*time.Second)
	defer cancel()
	asset, err := brandingAssetStore.Upload(ctx, file, utils.BrandingUploadOptions{
		Folder: path.Join("websites", tenantID, projectID), PublicID: "image-" + uuid.NewString(),
	})
	if err != nil {
		log.Printf("website image upload failed: %v", err)
		return websiteAIError(c, http.StatusBadGateway, "The image could not be stored. Try again")
	}
	return c.Status(http.StatusCreated).JSON(responses.GeneralResponse{Status: http.StatusCreated, Data: fiber.Map{
		"url": asset.URL, "width": validated.Width, "height": validated.Height,
	}})
}
