//go:build integration

package routes

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"reflect"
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

	// Saving one section refreshes that section only, with the same result as a full refresh.
	blocks := f.DB.Collection(utils.GetProjectCollectionName(tenant.Hex(), project.Hex(), "visualBlocks"))
	if _, err := blocks.InsertOne(f.Ctx, bson.M{"id": "footer", "localization": bson.M{"en": bson.M{"note": "Bye"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := blocks.UpdateOne(f.Ctx, bson.M{"id": "hero"}, bson.M{"$set": bson.M{"localization.en": bson.M{"heading": "Hello again", "text": "New"}}}); err != nil {
		t.Fatal(err)
	}
	rows := func(query string) map[string]string {
		t.Helper()
		var result struct {
			Data []models.TranslationEntry `json:"data"`
		}
		if err := json.Unmarshal([]byte(expect(200, "GET", "/editor/translations?locale=tr"+query, "admin", "")), &result); err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		for _, entry := range result.Data {
			found[entry.ResourceID+"."+entry.PropertyPath] = fmt.Sprintf("%s %s %q %v", entry.Status, entry.SourceText, entry.TranslatedText, entry.IsActive)
		}
		return found
	}
	const hero = `{"resourceType":"visualBlocks","resourceId":"hero"}`
	expect(400, "POST", "/reconcile", "admin", `{"resourceType":"visualBlocks"}`)
	expect(400, "POST", "/reconcile", "admin", `{`)
	expect(404, "POST", "/reconcile", "designer", `{"resourceType":"sitePages","resourceId":"home"}`)
	expect(404, "POST", "/reconcile", "admin", `{"resourceType":"users","resourceId":"home"}`)
	expect(200, "POST", "/reconcile", "designer", hero)
	want := map[string]string{
		"hero.heading": `outdated Hello again "Merhaba" true`,
		"hero.text":    `missing New "" true`,
	}
	if got := rows("&resourceId=hero&resourceId=footer"); !reflect.DeepEqual(got, want) {
		t.Fatalf("after refreshing hero: %v", got)
	}
	want["home.title"] = `current Welcome "Hoş geldiniz" true`
	if got := rows(""); !reflect.DeepEqual(got, want) {
		t.Fatalf("other records changed: %v", got)
	}
	expect(200, "POST", "/reconcile", "admin", "")
	want["footer.note"] = `missing Bye "" true`
	if got := rows(""); !reflect.DeepEqual(got, want) {
		t.Fatalf("a full refresh disagrees: %v", got)
	}
	if _, err := blocks.DeleteOne(f.Ctx, bson.M{"id": "hero"}); err != nil {
		t.Fatal(err)
	}
	expect(200, "POST", "/reconcile", "admin", hero)
	if got := rows("&resourceId=hero"); got["hero.heading"] != `outdated Hello again "Merhaba" false` || got["hero.text"] != `missing New "" false` {
		t.Fatalf("a deleted section keeps its translations active: %v", got)
	}
	if got := rows("&resourceId=nothing"); len(got) != 0 {
		t.Fatalf("unknown record lists %v", got)
	}
}
