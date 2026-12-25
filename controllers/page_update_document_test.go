package controllers

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
)

func TestPageUpdateDocumentIncludesEmptyRequests(t *testing.T) {
	var page models.PageModel
	if err := json.Unmarshal([]byte(`{"name":"P","requests":[]}`), &page); err != nil {
		t.Fatal(err)
	}
	doc, err := pageUpdateDocument(page, []byte(`{"name":"P","requests":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["$set"].(bson.M)["requests"]; !ok {
		t.Fatal("empty requests omitted; old definitions would remain")
	}
}

func TestPageUpdateDocumentIncludesEmptyFiltersWhenRequestContainsFilters(t *testing.T) {
	doc, err := pageUpdateDocument(models.PageModel{
		Name:    "Reports",
		Slug:    "reports",
		Filters: []models.PageFilterDefinition{},
	}, []byte(`{"name":"Reports","slug":"reports","filters":[]}`))
	if err != nil {
		t.Fatalf("pageUpdateDocument() error = %v", err)
	}

	updateSet, ok := doc["$set"].(bson.M)
	if !ok {
		t.Fatalf("$set = %T, want bson.M", doc["$set"])
	}
	filters, ok := updateSet["filters"]
	if !ok {
		t.Fatal("filters was omitted from update document")
	}
	if reflect.ValueOf(filters).Len() != 0 {
		t.Fatalf("filters length = %d, want 0", reflect.ValueOf(filters).Len())
	}
}

func TestPageUpdateDocumentOmitsNilFiltersWhenRequestOmitsFilters(t *testing.T) {
	doc, err := pageUpdateDocument(models.PageModel{
		Name: "Reports",
		Slug: "reports",
	}, []byte(`{"name":"Reports","slug":"reports"}`))
	if err != nil {
		t.Fatalf("pageUpdateDocument() error = %v", err)
	}

	updateSet, ok := doc["$set"].(bson.M)
	if !ok {
		t.Fatalf("$set = %T, want bson.M", doc["$set"])
	}
	if _, ok := updateSet["filters"]; ok {
		t.Fatal("filters should be omitted when the request omits filters")
	}
}

func TestPageUpdateDocumentIncludesTableNestedRows(t *testing.T) {
	doc, err := pageUpdateDocument(models.PageModel{
		Name: "Orders",
		Sections: []models.Section{{
			Type: models.SectionTypeComponent,
			Component: &models.ComponentBlock{
				ID:   "orders-table",
				Type: models.ComponentTypeTable,
				Table: &models.TableComponentConfig{
					NestedRows: &models.TableNestedRowsConfig{
						Enabled: true,
						Field:   "product",
						Header:  "Products",
						Columns: []models.TableNestedRowColumnConfig{
							{Field: "productDavinciId", DisplayName: "Davinci ID", Type: "number"},
							{Field: "productId", DisplayName: "Product ID"},
							{Field: "quantity", DisplayName: "Quantity", Type: "number"},
						},
					},
				},
			},
		}},
	}, []byte(`{"name":"Orders","sections":[]}`))
	if err != nil {
		t.Fatalf("pageUpdateDocument() error = %v", err)
	}

	updateSet, ok := doc["$set"].(bson.M)
	if !ok {
		t.Fatalf("$set = %T, want bson.M", doc["$set"])
	}
	sections, ok := updateSet["sections"].(bson.A)
	if !ok || len(sections) != 1 {
		t.Fatalf("sections = %#v, want one section", updateSet["sections"])
	}
	section, ok := sections[0].(bson.M)
	if !ok {
		t.Fatalf("section = %T, want bson.M", sections[0])
	}
	component, ok := section["component"].(bson.M)
	if !ok {
		t.Fatalf("component = %#v, want bson.M", section["component"])
	}
	table, ok := component["table"].(bson.M)
	if !ok {
		t.Fatalf("table = %#v, want bson.M", component["table"])
	}
	nestedRows, ok := table["nestedRows"].(bson.M)
	if !ok {
		t.Fatalf("nestedRows = %#v, want bson.M", table["nestedRows"])
	}
	if nestedRows["field"] != "product" {
		t.Fatalf("nestedRows.field = %#v, want product", nestedRows["field"])
	}
}

func TestPageUpdateDocumentRoundTripsAndClearsThemes(t *testing.T) {
	rawSet := []byte(`{"name":"Accounts","theme":{"preset":"executive","mode":"system","allowPersonalization":true,"page":{"accent":"#115e59"}},"sections":[{"type":"component","component":{"id":"t1","type":"table","table":{"theme":{"preset":"night","mode":"dark","table":{"zebra":true}}}}}]}`)
	var page models.PageModel
	if err := json.Unmarshal(rawSet, &page); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	doc, err := pageUpdateDocument(page, rawSet)
	if err != nil {
		t.Fatalf("pageUpdateDocument() error = %v", err)
	}
	updateSet := doc["$set"].(bson.M)
	pageTheme, ok := updateSet["theme"].(bson.M)
	if !ok || pageTheme["preset"] != "executive" || pageTheme["mode"] != "system" {
		t.Fatalf("page theme = %#v, want executive/system", updateSet["theme"])
	}
	sections := updateSet["sections"].(bson.A)
	table := sections[0].(bson.M)["component"].(bson.M)["table"].(bson.M)
	tableTheme, ok := table["theme"].(bson.M)
	if !ok || tableTheme["preset"] != "night" || tableTheme["mode"] != "dark" {
		t.Fatalf("table theme = %#v, want night/dark", table["theme"])
	}

	rawClear := []byte(`{"name":"Accounts","theme":null}`)
	var cleared models.PageModel
	if err := json.Unmarshal(rawClear, &cleared); err != nil {
		t.Fatalf("json.Unmarshal(clear) error = %v", err)
	}
	clearDoc, err := pageUpdateDocument(cleared, rawClear)
	if err != nil {
		t.Fatalf("pageUpdateDocument(clear) error = %v", err)
	}
	if _, exists := clearDoc["$set"].(bson.M)["theme"]; exists {
		t.Fatal("cleared theme should not remain in $set")
	}
	unset, ok := clearDoc["$unset"].(bson.M)
	if !ok || unset["theme"] != "" {
		t.Fatalf("$unset = %#v, want theme unset", clearDoc["$unset"])
	}

	rawOmit := []byte(`{"name":"Accounts"}`)
	omitDoc, err := pageUpdateDocument(models.PageModel{Name: "Accounts"}, rawOmit)
	if err != nil {
		t.Fatalf("pageUpdateDocument(omit) error = %v", err)
	}
	if _, hasUnset := omitDoc["$unset"]; hasUnset {
		t.Fatalf("omitting theme should not emit $unset: %#v", omitDoc["$unset"])
	}
}
