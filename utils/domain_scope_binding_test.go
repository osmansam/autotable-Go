package utils

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestDomainRuntimeExpectedScopeOnlyNarrowsResolvedProject(t *testing.T) {
	for _, resolver := range []struct {
		name string
		run  func(*fiber.Ctx) (string, string, error)
	}{{"slugs", GetTenantAndProjectFromSlugs}, {"context", GetTenantAndProjectContext}} {
		t.Run(resolver.name, func(t *testing.T) {
			setupMiniRedis(t)
			seedRequestProject(t, "acme", "shop", "507f1f77bcf86cd799439011", "507f1f77bcf86cd799439012")
			t.Cleanup(OverrideProjectActiveChecker(func(context.Context, string, string) (bool, error) { return true, nil }))
			app := fiber.New()
			app.Get("/:tenantSlug/:projectSlug", func(c *fiber.Ctx) error {
				_, _, err := resolver.run(c)
				if errors.Is(err, ErrProjectMismatch) {
					return c.SendStatus(409)
				}
				if err != nil {
					return c.SendStatus(500)
				}
				return c.SendStatus(200)
			})
			for _, tc := range []struct {
				tenant, project string
				want            int
			}{
				{"", "", 200}, {"507f1f77bcf86cd799439011", "507f1f77bcf86cd799439012", 200},
				{"507f1f77bcf86cd799439011", "507f1f77bcf86cd799439013", 409}, {"other", "507f1f77bcf86cd799439012", 409}, {"507f1f77bcf86cd799439011", "", 409},
			} {
				req := httptest.NewRequest("GET", "/acme/shop", nil)
				if tc.tenant != "" {
					req.Header.Set("X-AutoTable-Expected-Tenant-ID", tc.tenant)
				}
				if tc.project != "" {
					req.Header.Set("X-AutoTable-Expected-Project-ID", tc.project)
				}
				res, err := app.Test(req)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != tc.want {
					t.Errorf("expected scope %s/%s: status=%d want=%d", tc.tenant, tc.project, res.StatusCode, tc.want)
				}
			}
		})
	}
}
