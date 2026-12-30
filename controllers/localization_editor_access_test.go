package controllers

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/mongo"
)

func TestTranslationEditorFollowsRecordUpdatePermission(t *testing.T) {
	admins := models.RouteSpec{IsActive: true, IsAuthenticated: true, IsAuthorized: true, AuthorizeRole: []string{"admin"}}
	members := models.RouteSpec{IsActive: true, IsAuthenticated: true}
	disabled := models.RouteSpec{IsAuthenticated: true}
	ownRecords := models.RouteSpec{IsActive: true, IsAuthenticated: true, Access: &models.RecordAccessPolicy{}}
	for name, tc := range map[string]struct {
		role   string
		routes map[string]models.RouteSpec
		fail   error
		status int
		want   []string
	}{
		"role that may edit":                 {role: "admin", routes: map[string]models.RouteSpec{"sitePages": admins, "visualBlocks": admins}, status: 200, want: []string{"sitePages", "visualBlocks"}},
		"role that may not edit":             {role: "user", routes: map[string]models.RouteSpec{"sitePages": admins, "visualBlocks": admins}, status: 404},
		"only the records it may edit":       {role: "user", routes: map[string]models.RouteSpec{"sitePages": admins, "visualBlocks": members}, status: 200, want: []string{"visualBlocks"}},
		"editing switched off":               {role: "admin", routes: map[string]models.RouteSpec{"sitePages": disabled}, status: 404},
		"rules that depend on each record":   {role: "admin", routes: map[string]models.RouteSpec{"sitePages": ownRecords}, status: 404},
		"project without website records":    {role: "admin", status: 404},
		"access that could not be looked up": {role: "admin", fail: errors.New("offline"), status: 500},
	} {
		t.Run(name, func(t *testing.T) {
			app := fiber.New()
			app.Get("/", func(c *fiber.Ctx) error {
				c.Locals("tenantID", "tenant")
				c.Locals("projectID", "project")
				c.Locals("userRole", tc.role)
				return c.Next()
			}, requireTranslationEditor(func(tenantID, projectID, schemaName string) (*models.ContainerModel, error) {
				if tenantID != "tenant" || projectID != "project" {
					t.Fatalf("looked up %s/%s", tenantID, projectID)
				}
				if tc.fail != nil {
					return nil, tc.fail
				}
				route, ok := tc.routes[schemaName]
				if !ok {
					return nil, mongo.ErrNoDocuments
				}
				return &models.ContainerModel{Routes: models.Routes{UpdateDynamicModelItem: route}}, nil
			}), func(c *fiber.Ctx) error {
				entries := []models.TranslationEntry{{ResourceType: "sitePages"}, {ResourceType: "visualBlocks"}, {ResourceType: "page"}}
				names := []string{}
				for _, entry := range editableTranslationEntries(entries, editableTranslationResources(c)) {
					names = append(names, entry.ResourceType)
				}
				return c.JSON(names)
			})
			response, err := app.Test(httptest.NewRequest("GET", "/", nil))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", response.StatusCode, tc.status)
			}
			if tc.status != 200 {
				return
			}
			var got []string
			if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("entries = %v, want %v", got, tc.want)
			}
			for index := range got {
				if got[index] != tc.want[index] {
					t.Fatalf("entries = %v, want %v", got, tc.want)
				}
			}
		})
	}
}
