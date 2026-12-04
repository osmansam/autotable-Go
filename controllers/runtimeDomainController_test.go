package controllers

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestDomainRuntimeHTTPIdentityAndUnavailableAreDistinct(t *testing.T) {
	tenant := primitive.NewObjectID()
	secret := "0123456789abcdef0123456789abcdef"
	t.Setenv("TEST_RUNTIME_DOMAIN_TOKEN", secret)
	cfg := models.ProjectDomainConfig{Enabled: true, Targets: []models.DomainDeploymentTarget{{ID: "shared", TenantIDs: []primitive.ObjectID{tenant}}}, RuntimeCredentials: []models.DomainRuntimeCredential{{ID: "runtime", TargetID: "shared", TenantID: tenant, TokenEnv: "TEST_RUNTIME_DOMAIN_TOKEN"}}}
	previous := nativeDomainRoutingService.Load()
	ConfigureDomainRoutingService(services.NewDomainRoutingService(nil, cfg))
	t.Cleanup(func() { ConfigureDomainRoutingService(previous) })
	app := fiber.New()
	app.Get("/resolve", ResolveRuntimeDomain)
	for _, tc := range []struct {
		token  string
		status int
	}{{"", 401}, {"management.jwt.token", 401}, {secret, 503}} {
		req := httptest.NewRequest("GET", "/resolve?hostname=example.com", nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.status || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("credential/dependency boundary status=%d cache=%q", res.StatusCode, res.Header.Get("Cache-Control"))
		}
	}
}
