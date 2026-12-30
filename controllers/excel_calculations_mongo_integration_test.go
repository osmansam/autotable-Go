//go:build integration

package controllers

import (
	"encoding/json"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"github.com/osmansam/autotableGo/validators"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// The link column is called productId and the collection products, which the
// calculation has to tell apart.
func TestLinkedExcelImportCalculations(t *testing.T) {
	f := testmongo.New(t)
	t.Cleanup(configs.OverrideIntegrationDatabase(f.DB))
	previousRedis := configs.RedisClient
	configs.RedisClient = redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = configs.RedisClient.Close(); configs.RedisClient = previousRedis })
	tenant, project := primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex()

	files := importUploads(t,
		namedXLSX{"Order Items.xlsx", xlsxFixture(t, [][]interface{}{
			{"product_id", "quantity", "Gross", "Net"},
			{1, 2, "=D2*2|24", "=B2*VLOOKUP(A2,[1]Sheet1!A:C,3,0)|12"},
			{2, 1, "=D3*2|13", "=B3*VLOOKUP(A3,[1]Sheet1!A:C,3,0)|6.5"},
		}, "", "Products.xlsx")},
		namedXLSX{"Products.xlsx", xlsxFixture(t, [][]interface{}{{"product_id", "Name", "Price"}, {1, "Cup", 6}, {2, "Mug", 6.5}}, "C")})
	suggestions, links := suggestCalculations(files, suggestLinks(files, nil))
	plan := ImportPlan{Links: links}
	for _, suggestion := range suggestions {
		plan.Calculations = append(plan.Calculations, suggestion.ImportCalculation)
	}
	if _, _, err := importLinkedTables(f.Ctx, tenant, project, files, plan); err != nil {
		t.Fatal(err)
	}

	var container models.ContainerModel
	if err := utils.GetContainerCollectionForProject(tenant, project).FindOne(f.Ctx, bson.M{"schemaName": "orderItems"}).Decode(&container); err != nil {
		t.Fatal(err)
	}
	var stored bson.M
	if err := utils.GetDynamicCollectionForProject(tenant, project, "orderItems").FindOne(f.Ctx, bson.M{"quantity": 2}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored["net"] != float64(12) || stored["gross"] != float64(24) {
		t.Fatalf("stored = %v", stored)
	}
	// Editing the quantity later recalculates both, in the right order.
	if err := validators.PrepareMergedUpdateItem(tenant, project, &container, stored, map[string]interface{}{"quantity": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if stored["net"] != float64(30) || stored["gross"] != float64(60) {
		t.Fatalf("edited = %v", stored)
	}
	var added map[string]interface{}
	_ = json.Unmarshal([]byte(`{"quantity": 3}`), &added)
	added["productId"] = stored["productId"].(primitive.ObjectID).Hex()
	if err := validators.PrepareCreateItem(tenant, project, &container, added); err != nil {
		t.Fatal(err)
	}
	if added["net"] != float64(18) || added["gross"] != float64(36) {
		t.Fatalf("added = %v", added)
	}
}
