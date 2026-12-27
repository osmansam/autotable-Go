package controllers

import (
	"strings"
	"testing"

	"github.com/osmansam/autotableGo/models"
)

func TestBuildImportedPages(t *testing.T) {
	files := []*importTable{
		importFixture(t, "0", "Orders", []string{"No"}, []string{"A1"}),
		importFixture(t, "1", "Order Items", []string{"No"}, []string{"A1"}),
		importFixture(t, "2", "Customers", []string{"Name"}, []string{"Ece"}),
	}
	files[1].SchemaName = "lines" // renamed on the review screen
	taken := projectPages{slugs: map[string]bool{"siparisler": true}, nextOrder: 7}
	pages, err := buildImportedPages([]ImportPage{
		{Name: " Siparişler ", Tables: []ImportPageTable{{Key: "0", Title: "Orders"}, {Key: "1", Title: "Order  items"}}},
		{Name: "Customers", Tables: []ImportPageTable{{Key: "2", Title: "Customers"}}},
	}, files, taken)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 || pages[0].Name != "Siparişler" || pages[0].Slug != "siparisler-2" || pages[0].Order != 7 || pages[1].Order != 8 {
		t.Fatalf("pages = %#v", pages)
	}
	panel := pages[0].Sections[0].Cells[0].Components[0]
	if panel.Type != "tabPanel" || len(panel.Tabs) != 2 || panel.Tabs[1].Title != "Order items" || panel.Tabs[1].Components[0].DataBinding.SchemaName != "lines" {
		t.Fatalf("tabs = %#v", panel)
	}
	single := pages[1].Sections[0].Cells[0].Components[0]
	if single.Type != "table" || single.DataBinding.SchemaName != "customers" {
		t.Fatalf("table = %#v", single)
	}
	for i := range pages {
		if err := models.ValidatePageTableConfig(&pages[i]); err != nil {
			t.Error(err)
		}
		if err := models.ValidatePageRuntimeConfig(&pages[i]); err != nil {
			t.Error(err)
		}
	}
}

func TestBuildImportedPagesRejectsBadPlans(t *testing.T) {
	files := []*importTable{importFixture(t, "0", "Orders", []string{"No"}, []string{"A1"})}
	orders := ImportPageTable{Key: "0", Title: "Orders"}
	for want, plan := range map[string][]ImportPage{
		"needs a name":     {{Name: " ", Tables: []ImportPageTable{orders}}},
		"every page and":   {{Name: "Orders", Tables: []ImportPageTable{{Key: "0"}}}},
		"nothing to show":  {{Name: "Orders"}},
		"not uploaded":     {{Name: "Orders", Tables: []ImportPageTable{{Key: "5", Title: "X"}}}},
		"only be on one":   {{Name: "A", Tables: []ImportPageTable{orders}}, {Name: "B", Tables: []ImportPageTable{orders}}},
		"at most 100 char": {{Name: strings.Repeat("ş", 101), Tables: []ImportPageTable{orders}}},
	} {
		if _, err := buildImportedPages(plan, files, projectPages{slugs: map[string]bool{}}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestFreePageSlug(t *testing.T) {
	taken := map[string]bool{"login": true}
	for _, test := range [][2]string{{"Müşteri IŞIKLARI", "musteri-isiklari"}, {"Login", "login-2"}, {"R&D / 2026", "r-d-2026"}, {"注文", "page"}, {"客户", "page-2"}} {
		if got := freePageSlug(test[0], taken); got != test[1] {
			t.Errorf("%q = %q, want %q", test[0], got, test[1])
		}
	}
}
