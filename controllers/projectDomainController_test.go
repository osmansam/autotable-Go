package controllers

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
)

func TestDomainManagementBodyRejectsOwnershipInjection(t *testing.T) {
	app := fiber.New()
	app.Post("/", func(c *fiber.Ctx) error {
		var body struct {
			Hostname string `json:"hostname"`
		}
		if err := decodeDomainBody(c, &body); err != nil {
			return c.SendStatus(400)
		}
		return c.SendStatus(200)
	})
	for _, body := range []string{`{"hostname":"example.com","tenantId":"other"}`, `{"hostname":"example.com","projectId":"other"}`, `{"hostname":"example.com"} junk`} {
		res, err := app.Test(domainJSONRequest("POST", "/", body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 400 {
			t.Fatalf("ownership/malformed input accepted: %d", res.StatusCode)
		}
	}
}
func domainJSONRequest(method, path, body string) *http.Request {
	return httptest.NewRequest(method, path, strings.NewReader(body))
}

func TestDomainManagementErrorsAreSanitizedAndRetryable(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{repositories.ErrDomainConflict, 409}, {repositories.ErrDomainQuota, 409}, {&repositories.DomainRateLimitError{RetryAfter: 90 * time.Second}, 429}, {services.ErrManagementForbidden, 403}, {services.ErrDomainInvalid, 400}, {errors.New("provider-token-must-not-leak"), 503},
	} {
		app := fiber.New()
		app.Get("/", func(c *fiber.Ctx) error { return domainManagementError(c, tc.err) })
		res, err := app.Test(httptest.NewRequest("GET", "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != tc.status || strings.Contains(string(body), "provider-token-must-not-leak") {
			t.Fatalf("error boundary status=%d body=%s", res.StatusCode, body)
		}
		if tc.status == 429 && res.Header.Get("Retry-After") != "90" {
			t.Fatal("rate limit retry timing omitted")
		}
	}
}
