package websitestarter

import (
	"encoding/json"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"reflect"
	"strings"
	"testing"
)

func TestStarterIsBoundToNewProjectWithoutSourceAccounts(t *testing.T) {
	p := models.Project{ID: primitive.NewObjectID(), TenantID: primitive.NewObjectID(), TenantSlug: "northwind", Slug: "store", Name: "Northwind & Co"}
	b, err := Build(p)
	if err != nil {
		t.Fatal(err)
	}
	schemas := map[string]bool{}
	for _, c := range b.Containers {
		schemas[c.SchemaName] = true
		if c.TenantID == nil || *c.TenantID != p.TenantID || c.ProjectID == nil || *c.ProjectID != p.ID || !strings.Contains(c.CollectionName, p.ID.Hex()) {
			t.Fatalf("unscoped schema: %s", c.SchemaName)
		}
	}
	for _, schema := range []string{"siteConfig", "sitePages", "visualBlocks", "reusableBlocks", "navigationMenus", "contentCollections"} {
		if !schemas[schema] {
			t.Fatalf("missing %s", schema)
		}
	}
	config := b.Records["siteConfig"][0]
	if config["projectKey"] != "store" {
		t.Fatalf("source project leaked into config: %v", config)
	}
	page := b.Records["sitePages"][0]
	if page["slug"] != "home" || page["status"] != "published" {
		t.Fatalf("no published starter homepage: %v", page)
	}
	raw, _ := json.Marshal(b.Records)
	if strings.Contains(string(raw), "acme") || strings.Contains(string(raw), "api-production") || b.Records["auth"] != nil {
		t.Fatal("production identity or accounts leaked")
	}
	if config["seo"].(map[string]interface{})["siteName"] != "Northwind & Co" {
		t.Fatal("website name was not applied")
	}
	var loader bool
	for _, c := range b.Containers {
		for _, w := range c.Workflows {
			if w.Name == "loadPublicPage" {
				loader = true
				for _, s := range w.Steps {
					if s.Type == "query_dynamic_api" {
						t.Fatal("starter relies on source-tenant API credentials")
					}
				}
			}
		}
	}
	if !loader {
		t.Fatal("public page cannot load without its workflow")
	}
	b.Records["siteConfig"][0]["projectKey"] = "mutated"
	again, err := Build(p)
	if err != nil || again.Records["siteConfig"][0]["projectKey"] != "store" {
		t.Fatal("starter instances share mutable state")
	}
}

func TestStarterRecordsSatisfyTheirOwnSchemaAndEditorWorkflow(t *testing.T) {
	p := models.Project{ID: primitive.NewObjectID(), TenantID: primitive.NewObjectID(), Slug: "store", Name: "Store"}
	bundle, err := Build(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range bundle.Containers {
		for _, record := range bundle.Records[c.SchemaName] {
			if err = utils.ValidateContainerModel(map[string]interface{}(record), c); err != nil {
				t.Errorf("%s starter record rejected: %v", c.SchemaName, err)
			}
		}
		if c.SchemaName == "sitePages" {
			found := false
			for _, w := range c.Workflows {
				if w.Name == "reorderPageBlocks" {
					found = true
				}
			}
			if !found {
				t.Error("page editor cannot reorder sections")
			}
		}
	}
}

func TestWebsiteRawContentRoutesRequireProjectAdministrator(t *testing.T) {
	p := models.Project{ID: primitive.NewObjectID(), TenantID: primitive.NewObjectID(), Slug: "store", Name: "Store"}
	bundle, err := Build(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range bundle.Containers {
		value := reflect.ValueOf(c.Routes)
		for i := 0; i < value.NumField(); i++ {
			route := value.Field(i).Interface().(models.RouteSpec)
			if !route.IsActive {
				continue
			}
			if !route.IsAuthenticated || !route.IsAuthorized || !reflect.DeepEqual(route.AuthorizeRole, []string{"admin", "superAdmin"}) {
				t.Errorf("%s.%s exposes raw content without administrator authorization", c.SchemaName, value.Type().Field(i).Name)
			}
		}
	}
}

func TestWebsitePublicWorkflowsOnlyReadPublishedContent(t *testing.T) {
	p := models.Project{ID: primitive.NewObjectID(), TenantID: primitive.NewObjectID(), Slug: "store", Name: "Store"}
	bundle, err := Build(p)
	if err != nil {
		t.Fatal(err)
	}
	foundIndex := false
	for _, c := range bundle.Containers {
		for _, w := range c.Workflows {
			if w.IsAuthenticated || w.IsAuthorized {
				continue
			}
			if c.SchemaName != "siteConfig" || (w.Name != "loadPublicPage" && w.Name != "loadPublicSite") {
				t.Errorf("unexpected anonymous workflow %s/%s", c.SchemaName, w.Name)
			}
			if w.Name == "loadPublicSite" {
				foundIndex = true
				matchedPublished := false
				for _, s := range w.Steps {
					if s.TargetSchema == "sitePages" && s.Type == "find_records" {
						filter, _ := s.Config["filter"].(map[string]interface{})
						matchedPublished = filter["status"] == "published"
					}
				}
				if !matchedPublished {
					t.Error("public site index does not restrict page status")
				}
			}
		}
	}
	if !foundIndex {
		t.Error("protected content needs a published-only public site loader")
	}
}
