package controllers

import (
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func importFixture(t *testing.T, key, name string, rows ...[]string) *importTable {
	t.Helper()
	table, err := buildImportTable(key, name+".xlsx", rows)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func findLink(links []ImportLink, source, column string) *ImportLink {
	for i := range links {
		if links[i].Source == source && links[i].Column == column {
			return &links[i]
		}
	}
	return nil
}

func TestImportHeadersKeepTheirColumnsAndLabels(t *testing.T) {
	table := importFixture(t, "0", "Müşteriler", []string{"Müşteri Adı", "", "Kod", "Kod"}, []string{"Ayşe", "stray", "0012", "7"}, []string{}, []string{"Işık", "", "0400", "8"})
	if table.SchemaName != "musteriler" || len(table.Records) != 2 || table.Records[1].Ref != "row:4" {
		t.Fatalf("table = %#v", table)
	}
	want := []importColumn{{"musteriAdi", "Müşteri Adı", "string"}, {"kod", "Kod", "string"}, {"kod2", "Kod", "int"}}
	for i, column := range want {
		if table.Columns[i] != column {
			t.Fatalf("column %d = %#v, want %#v", i, table.Columns[i], column)
		}
	}
	if got := table.Records[0].Values["kod"]; got != "0012" {
		t.Fatalf("blank header shifted values: %q", got)
	}
}

func TestImportColumnType(t *testing.T) {
	for want, values := range map[string][][]string{
		"int":    {{"1", "0", "1"}, {"3", "12"}},
		"float":  {{"1", "2.5"}, {"0.5", "1.25"}},
		"bool":   {{"yes", "no"}},
		"string": {{"0532", "0541"}, {"+90532", "+90541"}, {"a", "1"}, {}},
		"date":   {{"2026-01-02"}},
	} {
		for _, sample := range values {
			if got := importColumnType(sample); got != want {
				t.Errorf("importColumnType(%v) = %q, want %q", sample, got, want)
			}
		}
	}
}

func TestLinkKey(t *testing.T) {
	for _, pair := range [][2]string{{" Ali  Yılmaz ", "ALİ YILMAZ"}, {"IŞIK", "ışık"}, {"42", "42.0"}, {"Ali", "ALI"}} {
		if linkKey(pair[0]) != linkKey(pair[1]) {
			t.Errorf("%q and %q should match", pair[0], pair[1])
		}
	}
	if linkKey("0012") == linkKey("12") {
		t.Error("leading zeros must stay significant")
	}
}

func TestSuggestLinks(t *testing.T) {
	customers := importFixture(t, "0", "Customers", []string{"ID", "Name", "Email"},
		[]string{"1", "Ali Yılmaz", "ali@x.com"}, []string{"2", "Ayşe Kaya", "ayse@x.com"}, []string{"3", "Can Demir", "can@x.com"})
	employees := importFixture(t, "1", "Employees", []string{"Code", "Full Name"}, []string{"E1", "Deniz"}, []string{"E2", "Ece"}, []string{"E3", "Fatma"})
	orders := importFixture(t, "2", "Orders", []string{"Order No", "Customer", "Quantity", "Sold by", "Approved by"},
		[]string{"1001", "Ali Yılmaz", "1", "E1", "E2"}, []string{"1002", "ayşe kaya", "2", "E2", "E1"}, []string{"1003", "Ali Yılmaz", "3", "E1", "E3"}, []string{"1004", "Can Demir", "1", "E3", "E1"})
	links := suggestLinks([]*importTable{customers, employees, orders}, nil)
	if len(links) != 3 {
		t.Fatalf("links = %#v", links)
	}
	if link := findLink(links, "2", "customer"); link == nil || link.Target.Key != "0" || link.MatchBy != "name" || link.ShowAs != "name" {
		t.Fatalf("customer link = %#v", link)
	}
	for _, column := range []string{"soldBy", "approvedBy"} {
		if link := findLink(links, "2", column); link == nil || link.Target.Key != "1" || link.MatchBy != "code" || link.ShowAs != "fullName" {
			t.Fatalf("%s link = %#v", column, link)
		}
	}

	existing := importFixture(t, "customers", "customers", []string{"Name"}, []string{"Ali Yılmaz"}, []string{"Ayşe Kaya"}, []string{"Can Demir"})
	existing.Kind = linkTargetExisting
	links = suggestLinks([]*importTable{orders}, []*importTable{existing})
	if len(links) != 1 || links[0].Target != (ImportLinkTarget{Kind: linkTargetExisting, Key: "customers"}) {
		t.Fatalf("existing links = %#v", links)
	}
}

func TestSuggestLinksUsesOneDirectionAndSecondColumn(t *testing.T) {
	// One order per customer: both columns are unique and overlap both ways.
	orders := importFixture(t, "0", "Orders", []string{"Customer", "Phone"}, []string{"Ali", "111"}, []string{"Ece", "222"}, []string{"Can", "333"})
	customers := importFixture(t, "1", "Customers", []string{"Name", "City"}, []string{"Ali", "Izmir"}, []string{"Ece", "Bursa"}, []string{"Can", "Ankara"})
	links := suggestLinks([]*importTable{orders, customers}, nil)
	if len(links) != 1 || links[0].Source != "0" {
		t.Fatalf("links = %#v", links)
	}

	rows := [][]string{{"Name", "Phone"}, {"Ali", "p1"}, {"Ali", "p2"}}
	sales := [][]string{{"Customer", "Customer phone"}, {"Ali", "p2"}}
	for i := 0; i < 20; i++ {
		person := []string{"Person " + strings.Repeat("x", i+1), "q" + strings.Repeat("1", i+1)}
		rows, sales = append(rows, person), append(sales, person)
	}
	people := importFixture(t, "1", "Customers", rows...)
	files := []*importTable{importFixture(t, "0", "Sales", sales...), people}
	links = suggestLinks(files, nil)
	if len(links) != 1 {
		t.Fatalf("links = %#v", links)
	}
	resolution, err := resolveLink(links[0], files[0], people)
	if err != nil || resolution.Report.Unresolved != 0 || resolution.Refs[0][0] != "row:3" {
		t.Fatalf("link %#v resolved to %#v, %v", links[0], resolution, err)
	}
}

func TestSuggestLinksToleratesTyposWithoutAMatchingHeader(t *testing.T) {
	customers := importFixture(t, "0", "Customers", []string{"Name"}, []string{"Ali Yılmaz"}, []string{"Ayşe Kaya"}, []string{"Can Demir"}, []string{"Ece Su"})
	orders := importFixture(t, "1", "Orders", []string{"Müşteri", "Note"}, []string{"ali yılmaz", "Ece Su"}, []string{"Ayşe Kaya", "gift"}, []string{"Can Demir", "late"}, []string{"Ayse Kaya", "call"}, []string{"Nobody", "x"})
	links := suggestLinks([]*importTable{customers, orders}, nil)
	if len(links) != 1 || links[0].Column != "musteri" || links[0].Target.Key != "0" {
		t.Fatalf("links = %#v", links)
	}
}

func TestSuggestLinksForNumberedShopFiles(t *testing.T) {
	for _, unique := range []bool{false, true} {
		repeat := "1"
		if unique {
			repeat = "3"
		}
		files := []*importTable{
			importFixture(t, "0", "Order Items", []string{"order_id", "product_id", "quantity"}, []string{"1", "2", "1"}, []string{"1", "1", "2"}, []string{"2", "3", "3"}, []string{"3", "1", "1"}),
			importFixture(t, "1", "Orders", []string{"order_id", "customer_id", "date"}, []string{"1", "2", "2026-01-01"}, []string{"2", "1", "2026-01-02"}, []string{"3", repeat, "2026-01-03"}),
			importFixture(t, "2", "Products", []string{"product_id", "name", "price"}, []string{"1", "Cup", "5"}, []string{"2", "Mug", "6"}, []string{"3", "Jar", "7"}),
			importFixture(t, "3", "Customers", []string{"customer_id", "name", "email"}, []string{"1", "Ali", "a@x.com"}, []string{"2", "Ece", "e@x.com"}, []string{"3", "Can", "c@x.com"}),
			importFixture(t, "4", "Payments", []string{"payment_id", "order_id", "amount"}, []string{"1", "1", "10"}, []string{"2", "2", "20"}, []string{"3", "3", "30"}),
		}
		links := suggestLinks(files, nil)
		want := map[string]string{"0.orderId": "1.orderId.orderId", "0.productId": "2.productId.name", "1.customerId": "3.customerId.name", "4.orderId": "1.orderId.orderId"}
		if len(links) != len(want) {
			t.Fatalf("unique=%v links = %#v", unique, links)
		}
		for _, link := range links {
			if got := link.Target.Key + "." + link.MatchBy + "." + link.ShowAs; want[link.Source+"."+link.Column] != got {
				t.Errorf("unique=%v %s.%s -> %s", unique, link.Source, link.Column, got)
			}
		}
	}
}

func problemFixture(t *testing.T) (ImportLink, *importTable, *importTable) {
	customers := importFixture(t, "0", "Customers", []string{"Name", "Phone"}, []string{"Ali Yılmaz", "111"}, []string{"Ali Yılmaz", "222"}, []string{"Ayşe Kaya", "333"})
	orders := importFixture(t, "1", "Orders", []string{"No", "Customer"}, []string{"A1", "Ali Yılmaz"}, []string{"A2", "Ali Yılmaz"}, []string{"A3", "Ayse Kayaa"}, []string{"A4", "Ayşe Kaya"}, []string{"A5", ""})
	return ImportLink{Source: "1", Column: "customer", Target: ImportLinkTarget{Kind: linkTargetFile, Key: "0"}, MatchBy: "name", ShowAs: "name"}, orders, customers
}

func TestResolveLinkNeverGuesses(t *testing.T) {
	link, orders, customers := problemFixture(t)
	resolution, err := resolveLink(link, orders, customers)
	if err != nil {
		t.Fatal(err)
	}
	report := resolution.Report
	if report.Total != 4 || report.Matched != 1 || report.MissingCount != 1 || report.AmbiguousCount != 2 || report.Unresolved != 3 {
		t.Fatalf("report = %#v", report)
	}
	if got := report.Missing[0].Candidates; len(got) != 1 || got[0].Ref != "row:4" {
		t.Fatalf("typo candidates = %#v", got)
	}
	if got := report.Ambiguous[0]; got.Row != 2 || len(got.Candidates) != 2 || !strings.Contains(got.Candidates[1].Label, "222") {
		t.Fatalf("ambiguous = %#v", got)
	}

	// The same name can be a different person in each row.
	link.RowChoices = map[string]string{report.Ambiguous[0].Key: "row:2", report.Ambiguous[1].Key: "row:3"}
	link.ValueChoices = map[string]string{report.Missing[0].Key: "row:4"}
	resolution, err = resolveLink(link, orders, customers)
	if err != nil || resolution.Report.Unresolved != 0 || resolution.Refs[0][0] != "row:2" || resolution.Refs[1][0] != "row:3" || resolution.Refs[2][0] != "row:4" {
		t.Fatalf("resolution = %#v, %v", resolution, err)
	}
	link.ValueChoices = map[string]string{report.Missing[0].Key: "row:99"}
	if _, err := resolveLink(link, orders, customers); err == nil {
		t.Fatal("unknown record accepted")
	}
}

func TestBuildLinkedImport(t *testing.T) {
	link, orders, customers := problemFixture(t)
	files := []*importTable{customers, orders}
	plan := ImportPlan{Links: []ImportLink{link}}
	if _, err := buildLinkedImport(plan, files, nil, "t", "p", time.Now()); err == nil || !strings.Contains(err.Error(), "still need a decision") {
		t.Fatalf("undecided import error = %v", err)
	}
	plan.Links[0].OnMissing, plan.Links[0].OnAmbiguous = linkResolveCreate, linkResolveEmpty
	imports, err := buildLinkedImport(plan, files, nil, "t", "p", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(imports) != 2 || imports[0].table != customers || imports[0].added != 1 || imports[1].leftEmpty != 2 {
		t.Fatalf("imports = %#v", imports)
	}
	created := imports[0].documents[3].(bson.M)
	if created["name"] != "Ayse Kayaa" || imports[1].documents[2].(bson.M)["customer"] != created["_id"] {
		t.Fatalf("created record not linked: %#v", created)
	}
	if got := imports[1].documents[3].(bson.M)["customer"]; got != customers.Records[2].ID {
		t.Fatalf("linked id = %v", got)
	}
	if _, filled := imports[1].documents[0].(bson.M)["customer"]; filled {
		t.Fatal("value left empty kept its text")
	}
	field := imports[1].fields[1]
	if field.Type != "objectId" || field.ObjectSchemaName != "customers" || field.PopulationSettings.DisplayFields[0] != "name" || field.Frontend.DisplayName != "Customer" {
		t.Fatalf("field = %#v", field)
	}
}

func TestBuildLinkedImportMultipleValues(t *testing.T) {
	tags := importFixture(t, "0", "Tags", []string{"Name"}, []string{"Red"}, []string{"Blue"})
	products := importFixture(t, "1", "Products", []string{"Title", "Colors"}, []string{"Cup", "red, BLUE, red"}, []string{"Mug", ""})
	link := ImportLink{Source: "1", Column: "colors", Target: ImportLinkTarget{Kind: linkTargetFile, Key: "0"}, MatchBy: "name", ShowAs: "name", Multiple: true}
	imports, err := buildLinkedImport(ImportPlan{Links: []ImportLink{link}}, []*importTable{tags, products}, nil, "t", "p", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ids := imports[1].documents[0].(bson.M)["colors"].([]primitive.ObjectID); len(ids) != 2 || ids[0] != tags.Records[0].ID {
		t.Fatalf("ids = %v", ids)
	}
	if imports[1].fields[1].Type != "objectIdArray" {
		t.Fatalf("field = %#v", imports[1].fields[1])
	}
}

func TestLinkValidation(t *testing.T) {
	link, orders, customers := problemFixture(t)
	files := []*importTable{customers, orders}
	back := ImportLink{Source: "0", Column: "phone", Target: ImportLinkTarget{Kind: linkTargetFile, Key: "1"}, MatchBy: "no", ShowAs: "no"}
	badMatch, badTarget, badTie, shownLink := link, link, link, link
	badMatch.MatchBy = "nope"
	badTarget.Target = ImportLinkTarget{Kind: linkTargetExisting, Key: "auth"}
	badTie.TieBreaker = &ImportTieBreaker{Column: "nope", MatchBy: "phone"}
	shownLink.ShowAs = "phone"
	self := ImportLink{Source: "0", Column: "phone", Target: ImportLinkTarget{Kind: linkTargetFile, Key: "0"}, MatchBy: "name", ShowAs: "name"}
	for name, links := range map[string][]ImportLink{"circle": {link, back}, "column": {badMatch}, "target": {badTarget}, "tie": {badTie}, "twice": {link, link}, "shown link": {shownLink, self}} {
		if err := validateLinks(links, files, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := validateLinks([]ImportLink{link, self}, files, nil); err != nil {
		t.Errorf("a file may link to itself: %v", err)
	}
	for _, name := range []string{"has space", "containers", "ORDERS"} {
		if err := applyPlanTables(ImportPlan{Tables: []ImportPlanTable{{Key: "0", SchemaName: name}}}, []*importTable{customers, orders}); err == nil {
			t.Errorf("schema name %q accepted", name)
		}
		customers.SchemaName = "customers"
	}
}
