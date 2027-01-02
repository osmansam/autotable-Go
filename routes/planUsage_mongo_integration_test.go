//go:build integration

package routes

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestPlanUsageMongoShowsOnlyTheSessionWorkspace(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(controllers.OverrideCollaborationDatabase(f.DB))
	t.Setenv("TENANT_JWT_SECRET", "plan-usage-route-test-secret")
	allowManagementSessions(t)
	previous := routeManagementAuthorizer
	t.Cleanup(func() { routeManagementAuthorizer = previous })
	mine, other := primitive.NewObjectID(), primitive.NewObjectID()
	if _, err := f.DB.Collection("tenants").InsertMany(f.Ctx, []interface{}{
		models.Tenant{ID: mine, Slug: "mine", Plan: models.PlanPro, IsActive: true}, models.Tenant{ID: other, Slug: "other", IsActive: true}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []primitive.ObjectID{mine, other, other} {
		if _, err := f.DB.Collection("projects").InsertOne(f.Ctx, models.Project{ID: primitive.NewObjectID(), TenantID: id}); err != nil {
			t.Fatal(err)
		}
	}
	call := func(role, scope string) (int, string) {
		t.Helper()
		routeManagementAuthorizer = collaborationRoutePolicy{tenantRoles: []string{role}, projectRoles: []string{models.ProjectRoleAdmin}}
		app := fiber.New() // Routes keep the authorizer they were registered with.
		TenantAuthRoutes(app)
		project := ""
		if scope == "project" {
			project = primitive.NewObjectID().Hex()
		}
		token, err := utils.GenerateTenantTokens(primitive.NewObjectID().Hex(), "person@example.test", mine.Hex(), project, []string{role}, scope)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest("GET", "/api/v1/tenant/plan-usage?tenantId="+other.Hex(), nil)
		request.Header.Set("Authorization", "Bearer "+token.AccessToken)
		response, err := app.Test(request, 10000)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	for _, role := range []string{models.TenantRoleOwner, models.TenantRoleAdmin, models.TenantRoleBilling, models.TenantRoleAuditor} {
		status, body := call(role, "tenant")
		var got struct {
			Data struct {
				Plan  models.Plan
				Usage []struct {
					Key         string
					Used, Limit int64
				}
			}
		}
		if err := json.Unmarshal([]byte(body), &got); status != 200 || err != nil || got.Data.Plan.Key != models.PlanPro || len(got.Data.Usage) != 4 || got.Data.Usage[0].Used != 1 || got.Data.Usage[0].Limit != 10 {
			t.Fatalf("%s: %d %s", role, status, body)
		}
	}
	if status, body := call(models.TenantRoleMember, "tenant"); status != 403 {
		t.Fatalf("member: %d %s", status, body)
	}
	if status, body := call(models.TenantRoleOwner, "project"); status != 403 {
		t.Fatalf("project session: %d %s", status, body)
	}
	app := fiber.New()
	TenantAuthRoutes(app)
	response, err := app.Test(httptest.NewRequest("GET", "/api/v1/tenant/plan-usage", nil))
	if err != nil || response.StatusCode != 401 {
		t.Fatalf("anonymous: %v %v", response, err)
	}
}
