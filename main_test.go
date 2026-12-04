package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
)

func TestArithmeticHandlers(t *testing.T) {
	app := fiber.New()
	app.Get("/sum", func(c *fiber.Ctx) error {
		value, err := Sum(c)
		if err != nil {
			return err
		}
		return c.JSON(value)
	})
	app.Get("/multiple", func(c *fiber.Ctx) error {
		value, err := Multiple(c)
		if err != nil {
			return err
		}
		return c.JSON(value)
	})
	for path, want := range map[string]string{
		"/sum?a=2&b=3":      "5",
		"/multiple?a=2&b=3": "6",
	} {
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
		if err != nil {
			t.Fatalf("app.Test(%s) error = %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		if string(body) != want {
			t.Fatalf("body = %q, want %q", body, want)
		}
	}
}

func TestArithmeticHandlerErrors(t *testing.T) {
	app := fiber.New()
	app.Get("/sum", func(c *fiber.Ctx) error {
		_, err := Sum(c)
		return err
	})
	app.Get("/multiple", func(c *fiber.Ctx) error {
		_, err := Multiple(c)
		return err
	})
	for _, path := range []string{"/sum?a=invalid&b=2", "/multiple?a=2&b=invalid"} {
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
		if err != nil {
			t.Fatalf("app.Test(%q) error = %v", path, err)
		}
		if resp.StatusCode < http.StatusBadRequest {
			t.Fatalf("%s status = %d, want error status", path, resp.StatusCode)
		}
	}
}

func TestCorsFromConfig(t *testing.T) {
	app := fiber.New()
	app.Use(corsFromConfig(&configs.Config{CorsWhitelist: []string{" https://example.com ", ""}}))
	app.Get("/", func(c *fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) })
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Origin", "https://example.com")
	resp, err := app.Test(req)
	if err != nil || resp.Header.Get("Access-Control-Allow-Origin") != "https://example.com" {
		t.Fatalf("CORS response = %#v, %v", resp.Header, err)
	}
	if resp.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("Allow-Credentials = %q", resp.Header.Get("Access-Control-Allow-Credentials"))
	}
	if resp.Header.Get("Vary") != "Origin" {
		t.Fatalf("Vary = %q, want Origin", resp.Header.Get("Vary"))
	}
}

func TestIsProduction(t *testing.T) {
	t.Setenv("NODE_ENV", "production")
	if !isProduction() {
		t.Fatal("isProduction() = false")
	}
	t.Setenv("NODE_ENV", "development")
	if isProduction() {
		t.Fatal("isProduction() = true")
	}
}

func TestValidateStartupSecurityConfiguration(t *testing.T) {
	t.Setenv("JWT_SECRET", "")
	t.Setenv("TENANT_JWT_SECRET", "c5ae13f4d06897b22c8e106fa471d3506e9c08ab32745f16b09d8e6a1257f3c0")
	t.Setenv("CONTAINER_JWT_SECRET", "")
	if err := validateStartupSecurityConfiguration(); err == nil {
		t.Fatal("validateStartupSecurityConfiguration() without JWT_SECRET error = nil")
	}

	t.Setenv("JWT_SECRET", "b2615c0e92f7483ad6810c9e7f024568a5e330c19bf607d40e8a672d195b3fc4")
	if err := validateStartupSecurityConfiguration(); err != nil {
		t.Fatalf("validateStartupSecurityConfiguration() error = %v", err)
	}
}

func TestConfigurePprof(t *testing.T) {
	for _, env := range []string{"production", "development"} {
		t.Run(env, func(t *testing.T) {
			t.Setenv("NODE_ENV", env)
			t.Setenv("ENABLE_PPROF", "")
			t.Setenv("OBSERVABILITY_TOKEN", "")
			app := fiber.New()
			configurePprof(app, ":3000")
			resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != 404 {
				t.Fatalf("pprof must be disabled by default, got %d", resp.StatusCode)
			}
		})
	}
}

func TestCorsWildcardPreflight(t *testing.T) {
	app := fiber.New()
	app.Use(corsFromConfig(&configs.Config{CorsWhitelist: []string{"https://*.fastdesign.autoapi.org"}}))
	app.Post("/", func(c *fiber.Ctx) error { return c.SendStatus(204) })
	for _, origin := range []string{"https://demo.fastdesign.autoapi.org", "https://demo.fastdesign.autoapi.org.evil.com"} {
		req := httptest.NewRequest(http.MethodOptions, "/", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "POST")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		want := ""
		if origin == "https://demo.fastdesign.autoapi.org" {
			want = origin
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != want {
			t.Errorf("origin %s: got %q want %q", origin, got, want)
		}
	}
}

func TestDomainCORSStableScopeAndRetryAfter(t *testing.T) {
	app := fiber.New()
	app.Use(corsFromConfig(&configs.Config{CorsWhitelist: []string{"https://panel.example.test"}}))
	app.Get("/domains", func(c *fiber.Ctx) error { c.Set("Retry-After", "60"); return c.SendStatus(429) })
	request := httptest.NewRequest(http.MethodOptions, "/domains", nil)
	request.Header.Set("Origin", "https://panel.example.test")
	request.Header.Set("Access-Control-Request-Method", "GET")
	request.Header.Set("Access-Control-Request-Headers", "x-autotable-expected-tenant-id,x-autotable-expected-project-id,authorization")
	response, err := app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	for _, header := range []string{"x-autotable-expected-tenant-id", "x-autotable-expected-project-id"} {
		if !strings.Contains(strings.ToLower(response.Header.Get("Access-Control-Allow-Headers")), header) {
			t.Fatalf("scope header rejected by browser preflight: %s", header)
		}
	}
	request = httptest.NewRequest(http.MethodGet, "/domains", nil)
	request.Header.Set("Origin", "https://panel.example.test")
	response, err = app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 429 || response.Header.Get("Access-Control-Allow-Origin") != "https://panel.example.test" || !strings.Contains(strings.ToLower(response.Header.Get("Access-Control-Expose-Headers")), "retry-after") {
		t.Fatalf("browser cannot observe backoff: %d %#v", response.StatusCode, response.Header)
	}
	request = httptest.NewRequest(http.MethodOptions, "/domains", nil)
	request.Header.Set("Origin", "https://untrusted.example.test")
	request.Header.Set("Access-Control-Request-Method", "GET")
	response, err = app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("customer origin gained management CORS trust")
	}
}
