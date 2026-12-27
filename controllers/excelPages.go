package controllers

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/options"
	"golang.org/x/text/unicode/norm"
)

const maxImportedPageName = 100

// ImportPage is a page to create with the import. One table fills the page;
// several become its tabs, in this order.
type ImportPage struct {
	Name   string            `json:"name"`
	Tables []ImportPageTable `json:"tables"`
}

type ImportPageTable struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// projectPages holds what new pages must not clash with.
type projectPages struct {
	slugs     map[string]bool
	nextOrder int
}

func loadProjectPages(ctx context.Context, tenantID, projectID string) (projectPages, error) {
	// The app itself serves /login, so a page there could not be opened.
	taken := projectPages{slugs: map[string]bool{"login": true}}
	cursor, err := utils.GetPageCollectionForProject(tenantID, projectID).Find(ctx, bson.M{},
		options.Find().SetProjection(bson.M{"name": 1, "slug": 1, "order": 1}))
	if err != nil {
		return taken, err
	}
	var pages []models.PageModel
	if err := cursor.All(ctx, &pages); err != nil {
		return taken, err
	}
	for _, page := range pages {
		slug := page.Slug
		if slug == "" {
			// The app opens a page without a slug by its name.
			slug = strings.Join(strings.Fields(strings.ToLower(page.Name)), "-")
		}
		taken.slugs[strings.ToLower(strings.Trim(slug, "/"))] = true
		taken.nextOrder = max(taken.nextOrder, page.Order+1)
	}
	return taken, nil
}

// buildImportedPages turns the page plan into pages without writing.
func buildImportedPages(plan []ImportPage, files []*importTable, taken projectPages) ([]models.PageModel, error) {
	used := map[string]bool{}
	pages := make([]models.PageModel, 0, len(plan))
	for _, planned := range plan {
		name, err := importedPageText(planned.Name)
		if err != nil {
			return nil, err
		}
		if len(planned.Tables) == 0 {
			return nil, fmt.Errorf("the page %q has nothing to show", name)
		}
		tabs := make([]models.TabPanelTab, 0, len(planned.Tables))
		for _, table := range planned.Tables {
			file := findImportTable(files, table.Key)
			if file == nil {
				return nil, fmt.Errorf("the page %q refers to a file that was not uploaded", name)
			}
			if used[file.Key] {
				return nil, fmt.Errorf("%q can only be on one page", file.FileName)
			}
			used[file.Key] = true
			title, err := importedPageText(table.Title)
			if err != nil {
				return nil, err
			}
			tabs = append(tabs, models.TabPanelTab{Title: title, Components: []models.ComponentBlock{{
				ID: importedPageID("cmp"), Type: "table", Title: title, Order: 1,
				DataBinding: &models.DataBinding{Kind: models.BindingKindSchema, SchemaName: file.SchemaName},
			}}})
		}
		component := tabs[0].Components[0]
		if len(tabs) > 1 {
			component = models.ComponentBlock{ID: importedPageID("cmp"), Type: "tabPanel", Order: 1, Tabs: tabs}
		}
		onSidebar := true
		pages = append(pages, models.PageModel{
			ID: primitive.NewObjectID(), Name: name, Icon: "MdTableChart", Slug: freePageSlug(name, taken.slugs),
			Order: taken.nextOrder + len(pages), IsOnSidebar: &onSidebar, IsAuthenticated: true,
			Sections: []models.Section{{ID: importedPageID("section"), Columns: 1, Gap: 16,
				Cells: []models.GridCell{{ID: importedPageID("cell"), Row: 1, Column: 1, Components: []models.ComponentBlock{component}}}}},
		})
	}
	return pages, nil
}

func importedPageText(value string) (string, error) {
	text := strings.Join(strings.Fields(value), " ")
	if text == "" {
		return "", fmt.Errorf("every page and tab needs a name")
	}
	if utf8.RuneCountInString(text) > maxImportedPageName {
		return "", fmt.Errorf("page and tab names can have at most %d characters", maxImportedPageName)
	}
	return text, nil
}

func importedPageID(kind string) string { return kind + "_" + primitive.NewObjectID().Hex() }

// freePageSlug makes a readable address and marks it as taken:
// "Sipariş Kalemleri" -> siparis-kalemleri.
func freePageSlug(name string, taken map[string]bool) string {
	var plain strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(identifierFold.Replace(name))) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			plain.WriteRune(r)
		case !unicode.Is(unicode.Mn, r):
			plain.WriteByte(' ')
		}
	}
	base := strings.Join(strings.Fields(plain.String()), "-")
	if base == "" {
		base = "page"
	}
	slug := base
	for i := 2; taken[slug]; i++ {
		slug = base + "-" + strconv.Itoa(i)
	}
	taken[slug] = true
	return slug
}
