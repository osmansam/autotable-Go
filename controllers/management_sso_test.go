package controllers

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
)

func TestSSOPublicEndpointsRequireTrustedOriginAndConfiguration(t *testing.T) {
	for _, key := range []string{"MANAGEMENT_SSO_ENCRYPTION_KEY", "MANAGEMENT_SSO_CALLBACK_URL", "MANAGEMENT_SSO_PANEL_URL", "MANAGEMENT_SSO_ALLOWED_HOSTS"} {
		t.Setenv(key, "")
	}
	config := configs.GetAppConfig()
	previous := config.CorsWhitelist
	config.CorsWhitelist = []string{"https://panel.example.test"}
	defer func() { config.CorsWhitelist = previous }()
	for _, handler := range []fiber.Handler{StartManagementSSO, CompleteManagementSSO} {
		for _, origin := range []string{"", "https://evil.test", "https://panel.example.test"} {
			app := fiber.New()
			app.Post("/", handler)
			req := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", origin)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			want := 403
			if origin == "https://panel.example.test" {
				want = 503
			}
			if resp.StatusCode != want || len(resp.Cookies()) != 0 || resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("origin=%q status=%d cookies=%v", origin, resp.StatusCode, resp.Cookies())
			}
		}
	}
}
func TestSSOCallbackDoesNotRedirectWithoutDeploymentSettings(t *testing.T) {
	t.Setenv("MANAGEMENT_SSO_ENCRYPTION_KEY", "")
	app := fiber.New()
	app.Get("/", ManagementSSOCallback)
	resp, err := app.Test(httptest.NewRequest("GET", "/?code=untrusted&state=untrusted&returnTo=https://evil.test", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 503 || resp.Header.Get("Location") != "" || len(resp.Cookies()) != 0 {
		t.Fatalf("unconfigured callback: %d %v", resp.StatusCode, resp.Header)
	}
}
func TestSSOErrorsHideProviderDetails(t *testing.T) {
	app := fiber.New()
	app.Get("/", func(c *fiber.Ctx) error { return managementSSOError(c, services.ErrSSONotLinked) })
	resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Data struct {
			Code string `json:"code"`
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 || body.Data.Code != "sso_not_linked" || len(resp.Cookies()) != 0 {
		t.Fatalf("response %d %+v", resp.StatusCode, body)
	}
}
func TestSSOCannotSwitchToAnotherTenantBeforeDatabaseAccess(t *testing.T) {
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals(middlewares.ManagementPrincipalLocalKey, models.ManagementPrincipal{UserID: "user", TenantID: "tenant-a", Scope: "tenant", ManagementAuthEvidence: models.ManagementAuthEvidence{SSOConnectionID: "connection"}})
		return c.Next()
	})
	app.Post("/", SwitchManagementTenant)
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{"tenantId":"tenant-b"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("cross-tenant switch status %d", resp.StatusCode)
	}
}
