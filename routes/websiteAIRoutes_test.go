package routes

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestWebsiteAIRoutesRejectAnonymousRequests(t *testing.T) {
	app := fiber.New()
	WebsiteAIRoutes(app)
	for _, path := range []string{"generate", "images"} {
		response, err := app.Test(httptest.NewRequest("POST", "/api/v1/acme/store/website-ai/"+path, nil))
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != 401 {
			t.Errorf("%s status = %d, want 401", path, response.StatusCode)
		}
	}
}
