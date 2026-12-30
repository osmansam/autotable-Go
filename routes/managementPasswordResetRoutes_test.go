package routes

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
)

func TestPasswordResetIsOffByDefaultAndChecksOrigin(t *testing.T) {
	t.Setenv("PASSWORD_RESET_ENABLED", "")
	cfg := configs.GetAppConfig()
	prior := cfg.CorsWhitelist
	cfg.CorsWhitelist = []string{"https://panel.example.test"}
	t.Cleanup(func() { cfg.CorsWhitelist = prior })
	app := fiber.New()
	ManagementPasswordResetRoutes(app)
	call := func(method, path, origin string) (int, string) {
		t.Helper()
		request := httptest.NewRequest(method, passwordResetBase+path, strings.NewReader(`{"email":"a@example.test"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", origin)
		response, err := app.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	if status, body := call("GET", "", ""); status != 200 || !strings.Contains(body, `"enabled":false`) {
		t.Fatalf("status = %d %s", status, body)
	}
	for _, path := range []string{"/request", "/complete"} {
		if status, _ := call("POST", path, "https://untrusted.example.test"); status != 403 {
			t.Errorf("%s accepted an untrusted origin: %d", path, status)
		}
		if status, _ := call("POST", path, "https://panel.example.test"); status != 404 {
			t.Errorf("%s available while disabled: %d", path, status)
		}
	}
}
