//go:build integration

package routes

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestWebsiteEditorsTranslateOnlyRecordsTheyMayEdit(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	redisServer := miniredis.RunT(t)
	previousRedis := configs.RedisClient
	configs.RedisClient = redis.NewClient(&redis.Options{Addr: redisServer.Addr(), MaxRetries: -1})
	t.Cleanup(func() {
		configs.RedisClient.Close()
		configs.RedisClient = previousRedis
		configs.RedisCircuitRecordSuccess()
	})
	t.Setenv("JWT_SECRET", "translation-editor-fixture-secret-at-least-32-characters")

	tenant, project := primitive.NewObjectID(), primitive.NewObjectID()
	insert := func(collection string, records ...interface{}) {
		t.Helper()
		if _, err := f.DB.Collection(collection).InsertMany(f.Ctx, records); err != nil {
			t.Fatal(err)
		}
	}
	insert("tenants", models.Tenant{ID: tenant, Slug: "northwind", IsActive: true})
	insert("projects", models.Project{ID: project, TenantID: tenant, TenantSlug: "northwind", Slug: "store", IsActive: true,
		SourceLocale: "en", DefaultLocale: "en", EnabledLocales: []string{"en", "tr"}})
	update := func(roles ...string) bson.M {
		return bson.M{"updateDynamicModelItem": models.RouteSpec{IsActive: true, IsAuthenticated: true, IsAuthorized: true, AuthorizeRole: roles}}
	}
	insert(utils.GetProjectCollectionName(tenant.Hex(), project.Hex(), "containers"),
		bson.M{"schemaName": "sitePages", "routes": update("admin")},
		bson.M{"schemaName": "visualBlocks", "routes": update("admin", "designer")})
	insert(utils.GetProjectCollectionName(tenant.Hex(), project.Hex(), "sitePages"),
		bson.M{"id": "home", "localization": bson.M{"en": bson.M{"title": "Welcome"}}})
	insert(utils.GetProjectCollectionName(tenant.Hex(), project.Hex(), "visualBlocks"),
		bson.M{"id": "hero", "localization": bson.M{"en": bson.M{"heading": "Hello"}}})

	tokens := map[string]string{}
	for _, role := range []string{"admin", "designer", "user"} {
		token, err := utils.GenerateTokens(primitive.NewObjectID().Hex(), role, tenant.Hex(), project.Hex(), "northwind", "store")
		if err != nil {
			t.Fatal(err)
		}
		tokens[role] = token.AccessToken
	}
	foreign, err := utils.GenerateTokens(primitive.NewObjectID().Hex(), "admin", primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex(), "other", "store")
	if err != nil {
		t.Fatal(err)
	}
	tokens["foreign"] = foreign.AccessToken

	app := fiber.New()
	LocalizationRoutes(app)
	send := func(method, path, identity, body string) (int, string) {
		t.Helper()
		request := httptest.NewRequest(method, "/api/v1/northwind/store/localization"+path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if tokens[identity] != "" {
			request.Header.Set("Authorization", "Bearer "+tokens[identity])
		}
		response, err := app.Test(request, 15000)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		content, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(content)
	}
	expect := func(want int, method, path, identity, body string) string {
		t.Helper()
		status, content := send(method, path, identity, body)
		if status != want {
			t.Fatalf("%s %s as %q = %d, want %d: %s", method, path, identity, status, want, content)
		}
		return content
	}
	key := func(resource, id, field string) string {
		return "/translations/tr/" + url.PathEscape("ozmishow:"+resource+":"+id+":"+field)
	}
	listed := func(identity string) map[string]string {
		t.Helper()
		var result struct {
			Data []models.TranslationEntry `json:"data"`
		}
		if err := json.Unmarshal([]byte(expect(200, "GET", "/editor/translations?locale=tr", identity, "")), &result); err != nil {
			t.Fatal(err)
		}
		texts := map[string]string{}
		for _, entry := range result.Data {
			texts[entry.ResourceType] = entry.TranslatedText
		}
		return texts
	}

	for identity, want := range map[string]int{"": 401, "user": 404, "foreign": 403} {
		expect(want, "POST", "/reconcile", identity, "")
		expect(want, "GET", "/editor/translations?locale=tr", identity, "")
		expect(want, "PATCH", key("sitePages", "home", "title"), identity, `{"translatedText":"Hayir"}`)
	}

	expect(200, "POST", "/reconcile", "designer", "")
	expect(200, "PATCH", key("sitePages", "home", "title"), "admin", `{"translatedText":"Hoş geldiniz"}`)
	expect(200, "PATCH", key("visualBlocks", "hero", "heading"), "designer", `{"translatedText":"Merhaba"}`)
	expect(404, "PATCH", key("sitePages", "home", "title"), "designer", `{"translatedText":"Degisti"}`)

	if got := listed("admin"); got["sitePages"] != "Hoş geldiniz" || got["visualBlocks"] != "Merhaba" {
		t.Fatalf("admin sees %v", got)
	}
	if got := listed("designer"); len(got) != 1 || got["visualBlocks"] != "Merhaba" {
		t.Fatalf("designer sees %v", got)
	}
	// The public site reads the same saved text.
	if public := expect(200, "GET", "/translations?locale=tr", "", ""); !strings.Contains(public, "Hoş geldiniz") {
		t.Fatalf("public translations: %s", public)
	}
	for _, route := range []struct{ method, path string }{{"POST", "/translations/generate"}, {"GET", "/translation-jobs/507f1f77bcf86cd799439011"}} {
		if status, content := send(route.method, route.path, "admin", `{"targetLocales":["tr"]}`); status != 404 && status != 405 {
			t.Fatalf("%s %s = %d: AI translation must stay with project managers: %s", route.method, route.path, status, content)
		}
	}
}
