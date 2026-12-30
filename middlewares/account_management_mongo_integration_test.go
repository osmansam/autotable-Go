//go:build integration

package middlewares

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestAccountManagementMongoMFAResponseOnProtectedContainers(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	t.Setenv("TENANT_JWT_SECRET", "protected-container-policy-test-secret")
	t.Setenv("NODE_ENV", "development")
	user, tenant, project := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	for _, item := range []struct {
		collection string
		doc        any
	}{
		{"users", models.User{ID: user, IsActive: true}},
		{"tenants", models.Tenant{ID: tenant, IsActive: true, SecurityPolicy: models.TenantSecurityPolicy{MFAMode: "all"}}},
		{"projects", models.Project{ID: project, TenantID: tenant, IsActive: true}},
		{"tenant_memberships", models.TenantMembership{ID: primitive.NewObjectID(), TenantID: tenant, UserID: user, Status: models.MembershipStatusActive, Roles: []string{models.TenantRoleMember}}},
		{"project_memberships", models.ProjectMembership{ID: primitive.NewObjectID(), TenantID: tenant, ProjectID: project, UserID: user, Status: models.MembershipStatusActive, Roles: []string{models.ProjectRoleViewer}}},
	} {
		if _, err := f.DB.Collection(item.collection).InsertOne(f.Ctx, item.doc); err != nil {
			t.Fatal(err)
		}
	}
	tokens, err := utils.GenerateTenantTokens(user.Hex(), "member@example.test", tenant.Hex(), project.Hex(), []string{models.ProjectRoleViewer}, "project")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := utils.ParseTenantRefreshToken(tokens.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	sessions := services.NewAuthSessionService(repositories.NewAuthSessionRepositoryWithCollection(f.DB.Collection("auth_sessions")))
	if err := sessions.Start(f.Ctx, services.AuthSessionStart{Identity: "management", FamilyID: claims.FamilyID, RefreshTokenID: claims.ID, Scope: "project", UserID: user.Hex(), TenantID: tenant.Hex(), ProjectID: project.Hex(), ExpiresAt: time.Unix(tokens.RTExpires, 0)}); err != nil {
		t.Fatal(err)
	}
	for _, enforced := range []bool{true, false} {
		if !enforced {
			if _, err := f.DB.Collection("tenants").UpdateOne(f.Ctx, bson.M{"_id": tenant}, bson.M{"$set": bson.M{"securityPolicy.mfaMode": "off"}}); err != nil {
				t.Fatal(err)
			}
		}
		for _, schema := range []string{"auth", "role"} {
			for _, cookie := range []bool{false, true} {
				container := &models.ContainerModel{SchemaName: schema, IsAuthContainer: schema == "auth"}
				app := fiber.New()
				app.Get("/api/v1/:tenantSlug/:projectSlug/dynamic/list", func(c *fiber.Ctx) error {
					return conditionalAuthenticationForContainer(c, "GetAllDynamicModelItems", tenant.Hex(), project.Hex(), container)
				}, func(c *fiber.Ctx) error { return c.SendStatus(204) })
				req := httptest.NewRequest("GET", "/api/v1/acme/inventory/dynamic/list?schemaName="+schema, nil)
				if cookie {
					req.Header.Set("Cookie", utils.ManagementProjectAuthCookieName("acme", "inventory", "access")+"="+tokens.AccessToken)
				} else {
					req.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
				}
				response, err := app.Test(req)
				if err != nil {
					t.Fatal(err)
				}
				if !enforced {
					response.Body.Close()
					if response.StatusCode != 204 {
						t.Fatalf("optional %s cookie=%v: %d", schema, cookie, response.StatusCode)
					}
					continue
				}
				var body struct{ Data struct{ Code string } }
				err = json.NewDecoder(response.Body).Decode(&body)
				response.Body.Close()
				if err != nil || response.StatusCode != 403 || body.Data.Code != "mfa_enrollment_required" || response.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("required %s cookie=%v: status=%d body=%+v cache=%q decode=%v", schema, cookie, response.StatusCode, body, response.Header.Get("Cache-Control"), err)
				}
			}
		}
	}
}
