package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
)

type fakeWebsiteImageStore struct{ folder string }

func (s *fakeWebsiteImageStore) Upload(_ context.Context, file io.Reader, options utils.BrandingUploadOptions) (models.BrandingAsset, error) {
	s.folder = options.Folder
	content, _ := io.ReadAll(file)
	if len(content) == 0 {
		return models.BrandingAsset{}, errors.New("empty")
	}
	return models.BrandingAsset{URL: "https://images.example/logo.png"}, nil
}
func (*fakeWebsiteImageStore) Delete(context.Context, string) error { return nil }

func websiteAIApp() *fiber.App {
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("tenantID", "tenant")
		c.Locals("projectID", "project")
		return c.Next()
	})
	app.Post("/generate", GenerateWebsiteAI)
	app.Post("/images", UploadWebsiteImage)
	return app
}

func TestWebsiteAIValidatesRequestsAndHidesProviderErrors(t *testing.T) {
	calls := 0
	var failure error
	previous := generateWebsiteContent
	generateWebsiteContent = func(context.Context, services.WebsiteAIRequest) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{"title":"Home"}`), failure
	}
	counted := 0
	previousCount := countWebsiteAIRequest
	countWebsiteAIRequest = func(_ context.Context, tenantID string) error {
		if tenantID != "tenant" {
			t.Errorf("counted for %q", tenantID)
		}
		counted++
		return errors.New("counter down")
	}
	t.Cleanup(func() { generateWebsiteContent, countWebsiteAIRequest = previous, previousCount })
	post := func(body string) (int, string) {
		response, err := websiteAIApp().Test(httptest.NewRequest("POST", "/generate", strings.NewReader(body)))
		if err != nil {
			t.Fatal(err)
		}
		content, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(content)
	}
	valid := `{"instructions":"Design","input":"A bakery"}`
	if status, _ := post(`{"input":""}`); status != 400 || calls != 0 || counted != 0 {
		t.Fatalf("status %d calls %d", status, calls)
	}
	if status, body := post(valid); status != 200 || !strings.Contains(body, `{"title":"Home"}`) || counted != 1 {
		t.Fatalf("%d %s", status, body)
	}
	for _, test := range []struct {
		err    error
		status int
	}{{services.ErrWebsiteAINotConfigured, 503}, {services.ErrWebsiteAIBusy, 429}, {services.ErrWebsiteAIIncomplete, 422}, {errors.New("provider secret"), 502}} {
		failure = test.err
		if status, body := post(valid); status != test.status || strings.Contains(body, "secret") {
			t.Fatalf("%v: %d %s", test.err, status, body)
		}
	}
}

func TestWebsiteImageUploadIsProjectScopedAndValidated(t *testing.T) {
	store := &fakeWebsiteImageStore{}
	previous := brandingAssetStore
	brandingAssetStore = store
	t.Cleanup(func() { brandingAssetStore = previous })
	upload := func(content []byte) int {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, _ := writer.CreateFormFile("file", "logo.png")
		_, _ = part.Write(content)
		_ = writer.Close()
		request := httptest.NewRequest("POST", "/images", &body)
		request.Header.Set("Content-Type", writer.FormDataContentType())
		response, err := websiteAIApp().Test(request)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode
	}
	var logo bytes.Buffer
	_ = png.Encode(&logo, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	if status := upload([]byte("<svg onload=alert(1)>")); status != 400 || store.folder != "" {
		t.Fatalf("invalid image status %d folder %q", status, store.folder)
	}
	if status := upload(logo.Bytes()); status != 201 || store.folder != "websites/tenant/project" {
		t.Fatalf("status %d folder %q", status, store.folder)
	}
}
