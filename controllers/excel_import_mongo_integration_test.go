//go:build integration

package controllers

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"github.com/xuri/excelize/v2"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestLinkedExcelImport(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	previousRedis := configs.RedisClient
	configs.RedisClient = redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = configs.RedisClient.Close(); configs.RedisClient = previousRedis })
	tenant, project := primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex()
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("tenantID", tenant)
		c.Locals("projectID", project)
		return c.Next()
	})
	app.Post("/analyze", AnalyzeExcelImport)
	app.Post("/import", UploadMultipleExcel)

	type sheet struct {
		name string
		rows [][]interface{}
	}
	post := func(path string, plan interface{}, sheets ...sheet) (int, map[string]interface{}) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for _, s := range sheets {
			book := excelize.NewFile()
			for i := range s.rows {
				cell, _ := excelize.CoordinatesToCellName(1, i+1)
				if err := book.SetSheetRow("Sheet1", cell, &s.rows[i]); err != nil {
					t.Fatal(err)
				}
			}
			part, _ := writer.CreateFormFile("files", s.name+".xlsx")
			if err := book.Write(part); err != nil {
				t.Fatal(err)
			}
			book.Close()
		}
		if plan != nil {
			raw, _ := json.Marshal(plan)
			_ = writer.WriteField("plan", string(raw))
		}
		writer.Close()
		request := httptest.NewRequest("POST", path, &body)
		request.Header.Set("Content-Type", writer.FormDataContentType())
		response, err := app.Test(request, 30000)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var decoded map[string]interface{}
		_ = json.NewDecoder(response.Body).Decode(&decoded)
		return response.StatusCode, decoded
	}
	data := func(schema string) []bson.M {
		t.Helper()
		cursor, err := utils.GetDynamicCollectionForProject(tenant, project, schema).Find(f.Ctx, bson.M{})
		if err != nil {
			t.Fatal(err)
		}
		var rows []bson.M
		if err := cursor.All(f.Ctx, &rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}

	customers := sheet{"Customers", [][]interface{}{{"Name", "City"}, {"Ali Yılmaz", "Izmir"}, {"Ayşe Kaya", "Bursa"}, {"Can Demir", "Ankara"}}}
	orders := sheet{"Orders", [][]interface{}{{"No", "Customer"}, {"A1", "ali yılmaz"}, {"A2", "Ayşe Kaya"}, {"A3", "Nobody"}}}

	// Orders first in the upload: order of files must not matter.
	status, response := post("/analyze", nil, orders, customers)
	if status != 200 {
		t.Fatalf("analyze: %d %v", status, response)
	}
	result := response["data"].(map[string]interface{})
	links := result["links"].([]interface{})
	if len(links) != 1 || len(data("orders")) != 0 {
		t.Fatalf("analyze: %v", result)
	}
	if status, response = post("/import", nil, orders, customers); status != 400 {
		t.Fatalf("import without review: %d %v", status, response)
	}
	plan := map[string]interface{}{"links": links}
	if status, response = post("/import", plan, orders, customers); status != 400 || len(data("customers")) != 0 {
		t.Fatalf("undecided import: %d %v", status, response)
	}
	links[0].(map[string]interface{})["onMissing"] = "empty"
	if status, response = post("/import", plan, orders, customers); status != 201 {
		t.Fatalf("import: %d %v", status, response)
	}
	before := data("customers")
	var container models.ContainerModel
	containers := utils.GetContainerCollectionForProject(tenant, project)
	if err := containers.FindOne(f.Ctx, bson.M{"schemaName": "orders"}).Decode(&container); err != nil {
		t.Fatal(err)
	}
	var rows []map[string]interface{}
	for _, row := range data("orders") {
		rows = append(rows, row)
	}
	populated, err := utils.PopulateItems(f.Ctx, tenant, project, &container, rows)
	if err != nil {
		t.Fatal(err)
	}
	if name := populated[0]["customer"].(map[string]interface{})["name"]; name != "Ali Yılmaz" {
		t.Fatalf("shown customer = %v", populated[0])
	}
	if _, filled := populated[2]["customer"]; filled {
		t.Fatalf("missing customer = %v", populated[2])
	}

	// Search finds orders by the linked customer's name, in this project only,
	// and only for roles that may see the column.
	service := services.NewDynamicService()
	search := func(schema *models.ContainerModel, key, role string) int {
		t.Helper()
		found, err := service.SearchDynamicItems(f.Ctx, services.SearchDynamicItemsInput{TenantID: tenant, ProjectID: project, Schema: "orders", SearchKey: key, Container: schema,
			AccessIdentityInput: services.AccessIdentityInput{UserRole: role}})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(found)
		var items []map[string]interface{}
		_ = json.Unmarshal(raw, &items)
		return len(items)
	}
	otherProject := primitive.NewObjectID().Hex()
	for _, collection := range []string{"customers", utils.GetProjectCollectionName(tenant, otherProject, "customers")} {
		if _, err := f.DB.Collection(collection).InsertOne(f.Ctx, bson.M{"_id": before[1]["_id"], "name": "Stranger"}); err != nil {
			t.Fatal(err)
		}
	}
	for key, want := range map[string]int{"ali": 1, "Kaya": 1, "A3": 1, "Stranger": 0, "nothing": 0} {
		if got := search(&container, key, "staff"); got != want {
			t.Errorf("search %q found %d orders, want %d", key, got, want)
		}
	}
	restricted, hidden := container, container
	restricted.Fields, hidden.Fields = append([]models.Field{}, container.Fields...), append([]models.Field{}, container.Fields...)
	for i := range restricted.Fields {
		if restricted.Fields[i].Name == "customer" {
			restricted.Fields[i].IsAuthorized, restricted.Fields[i].AuthorizeRole = true, []string{"manager"}
			hidden.Fields[i].IsSearchable = false
		}
	}
	if search(&restricted, "ali", "staff") != 0 || search(&restricted, "ali", "manager") != 1 || search(&hidden, "ali", "staff") != 0 {
		t.Error("search ignored the column's access rules")
	}

	// A later file links to the collection that now exists.
	invoices := sheet{"Invoices", [][]interface{}{{"Invoice", "Customer"}, {"F1", "Can Demir"}, {"F2", "Ayşe Kaya"}}}
	status, response = post("/analyze", nil, invoices)
	links = response["data"].(map[string]interface{})["links"].([]interface{})
	if status != 200 || len(links) != 1 || links[0].(map[string]interface{})["target"].(map[string]interface{})["kind"] != "existing" {
		t.Fatalf("existing suggestion: %d %v", status, response)
	}
	if status, response = post("/import", map[string]interface{}{"links": links}, invoices); status != 201 {
		t.Fatalf("existing import: %d %v", status, response)
	}
	after := data("customers")
	rawBefore, _ := json.Marshal(before)
	rawAfter, _ := json.Marshal(after)
	if !bytes.Equal(rawBefore, rawAfter) || data("invoices")[0]["customer"] != before[2]["_id"] {
		t.Fatal("existing records changed or the link is wrong")
	}

	// A name clash stops everything, and a failure partway leaves nothing.
	other := sheet{"Other", [][]interface{}{{"Name"}, {"x"}}}
	if status, _ = post("/import", map[string]interface{}{}, other, customers); status != 400 || len(data("other")) != 0 {
		t.Fatalf("name clash: %d", status)
	}
	blocked := bson.D{{Key: "collMod", Value: containers.Name()}, {Key: "validator", Value: bson.M{"schemaName": bson.M{"$ne": "second"}}}}
	if err := f.DB.RunCommand(f.Ctx, blocked).Err(); err != nil {
		t.Fatal(err)
	}
	second := sheet{"Second", [][]interface{}{{"Name"}, {"y"}}}
	if status, _ = post("/import", map[string]interface{}{}, other, second); status < 400 {
		t.Fatalf("blocked import: %d", status)
	}
	count, _ := containers.CountDocuments(f.Ctx, bson.M{})
	if count != 3 || len(data("other")) != 0 || len(data("second")) != 0 {
		t.Fatalf("partial import left data behind: %d schemas", count)
	}

	// Pages are created with the data, and removed with it if a page fails.
	pages := func() []models.PageModel {
		t.Helper()
		cursor, err := utils.GetPageCollectionForProject(tenant, project).Find(f.Ctx, bson.M{})
		if err != nil {
			t.Fatal(err)
		}
		var found []models.PageModel
		if err := cursor.All(f.Ctx, &found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if len(pages()) != 0 {
		t.Fatal("an import without a page plan created pages")
	}
	if _, err := utils.GetPageCollectionForProject(tenant, project).InsertOne(f.Ctx, models.PageModel{Name: "Stock", Slug: "stock", Order: 4}); err != nil {
		t.Fatal(err)
	}
	shelves, parts := sheet{"Shelves", [][]interface{}{{"Shelf"}, {"S1"}}}, sheet{"Parts", [][]interface{}{{"Part"}, {"P1"}}}
	pagePlan := func(second string) map[string]interface{} {
		return map[string]interface{}{"pages": []ImportPage{{Name: "Stock", Tables: []ImportPageTable{{Key: "0", Title: "Shelves"}, {Key: second, Title: "Parts"}}}}}
	}
	if status, response = post("/import", pagePlan("9"), shelves, parts); status != 400 || len(data("shelves")) != 0 || len(pages()) != 1 {
		t.Fatalf("bad page plan: %d %v", status, response)
	}
	// Refuse the page itself, after the rows and schemas have been written.
	pageCollection := utils.GetPageCollectionForProject(tenant, project)
	validate := func(rule bson.M) {
		t.Helper()
		if err := f.DB.RunCommand(f.Ctx, bson.D{{Key: "collMod", Value: pageCollection.Name()}, {Key: "validator", Value: rule}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	validate(bson.M{"slug": "stock"})
	status, response = post("/import", pagePlan("1"), shelves, parts)
	left, err := containers.CountDocuments(f.Ctx, bson.M{"schemaName": bson.M{"$in": bson.A{"shelves", "parts"}}})
	if status != 500 || err != nil || left != 0 || len(data("shelves")) != 0 || len(data("parts")) != 0 || len(pages()) != 1 {
		t.Fatalf("failed page left data behind: %d %v schemas=%d err=%v", status, response, left, err)
	}
	validate(bson.M{})
	if status, response = post("/import", pagePlan("1"), shelves, parts); status != 201 {
		t.Fatalf("import with a page: %d %v", status, response)
	}
	made := pages()
	if len(made) != 2 || made[1].Slug != "stock-2" || made[1].Order != 5 || len(made[1].Sections[0].Cells[0].Components[0].Tabs) != 2 {
		t.Fatalf("pages = %#v", made)
	}
}
