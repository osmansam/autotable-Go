package controllers

import (
	"archive/zip"
	"bytes"
	"fmt"
	"html"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
	"go.mongodb.org/mongo-driver/bson"
)

// xlsxFixture writes a workbook the way Excel saves it: formulas together with
// their last result. Cells are numbers, text, or "=formula|saved result".
// A formula "=shared" repeats the one above it. Books are linked workbooks.
func xlsxFixture(t testing.TB, rows [][]interface{}, moneyColumns string, books ...string) []byte {
	t.Helper()
	const relation = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	const space = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="` + relation + `"`
	const packageSpace = `xmlns="http://schemas.openxmlformats.org/package/2006/relationships"`
	var sheet strings.Builder
	for r, row := range rows {
		fmt.Fprintf(&sheet, `<row r="%d">`, r+1)
		for c, value := range row {
			letter, _ := excelize.ColumnNumberToName(c + 1)
			style := ""
			if r > 0 && strings.Contains(moneyColumns, letter) {
				style = ` s="1"`
			}
			text, isText := value.(string)
			switch {
			case value == nil:
			case isText && strings.HasPrefix(text, "="):
				formula, saved, _ := strings.Cut(text[1:], "|")
				tag := "<f>" + html.EscapeString(formula) + "</f>"
				if formula == "shared" {
					tag = `<f t="shared" si="0"/>`
				} else if r+1 < len(rows) && c < len(rows[r+1]) && strings.HasPrefix(fmt.Sprint(rows[r+1][c]), "=shared") {
					tag = fmt.Sprintf(`<f t="shared" ref="%s%d:%s99" si="0">%s</f>`, letter, r+1, letter, html.EscapeString(formula))
				}
				kind := ""
				if saved != "" && !isNumeric(saved) {
					kind = ` t="str"`
				}
				fmt.Fprintf(&sheet, `<c r="%s%d"%s%s>%s<v>%s</v></c>`, letter, r+1, style, kind, tag, saved)
			case isText:
				fmt.Fprintf(&sheet, `<c r="%s%d" t="inlineStr"><is><t>%s</t></is></c>`, letter, r+1, html.EscapeString(text))
			default:
				fmt.Fprintf(&sheet, `<c r="%s%d"%s><v>%v</v></c>`, letter, r+1, style, value)
			}
		}
		sheet.WriteString("</row>")
	}
	parts := map[string]string{
		"[Content_Types].xml":      `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/><Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/></Types>`,
		"_rels/.rels":              `<Relationships ` + packageSpace + `><Relationship Id="rId1" Type="` + relation + `/officeDocument" Target="xl/workbook.xml"/></Relationships>`,
		"xl/styles.xml":            `<styleSheet ` + space + `><numFmts count="1"><numFmt numFmtId="170" formatCode="&quot;$&quot;#,##0.00"/></numFmts><fonts count="1"><font/></fonts><fills count="1"><fill/></fills><borders count="1"><border/></borders><cellStyleXfs count="1"><xf/></cellStyleXfs><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="170" applyNumberFormat="1"/></cellXfs></styleSheet>`,
		"xl/worksheets/sheet1.xml": `<worksheet ` + space + `><sheetData>` + sheet.String() + `</sheetData></worksheet>`,
	}
	external, relations := "", `<Relationship Id="rId1" Type="`+relation+`/worksheet" Target="worksheets/sheet1.xml"/><Relationship Id="rId2" Type="`+relation+`/styles" Target="styles.xml"/>`
	for i, book := range books {
		external += fmt.Sprintf(`<externalReference r:id="rId%d"/>`, i+10)
		relations += fmt.Sprintf(`<Relationship Id="rId%d" Type="%s/externalLink" Target="externalLinks/externalLink%d.xml"/>`, i+10, relation, i+1)
		parts[fmt.Sprintf("xl/externalLinks/externalLink%d.xml", i+1)] = `<externalLink ` + space + `><externalBook r:id="rId1"/></externalLink>`
		parts[fmt.Sprintf("xl/externalLinks/_rels/externalLink%d.xml.rels", i+1)] = `<Relationships ` + packageSpace + `><Relationship Id="rId1" Type="x" Target="` + book + `" TargetMode="External"/></Relationships>`
	}
	if external != "" {
		external = "<externalReferences>" + external + "</externalReferences>"
	}
	parts["xl/workbook.xml"] = `<workbook ` + space + `><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets>` + external + `</workbook>`
	parts["xl/_rels/workbook.xml.rels"] = `<Relationships ` + packageSpace + `>` + relations + `</Relationships>`
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for name, body := range parts {
		writer, _ := archive.Create(name)
		_, _ = writer.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>` + body))
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

type namedXLSX struct {
	name string
	data []byte
}

func importUploads(t testing.TB, uploads ...namedXLSX) []*importTable {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, upload := range uploads {
		part, _ := writer.CreateFormFile("files", upload.name)
		_, _ = part.Write(upload.data)
	}
	writer.Close()
	request := httptest.NewRequest("POST", "/", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if err := request.ParseMultipartForm(1 << 25); err != nil {
		t.Fatal(err)
	}
	var tables []*importTable
	for i, header := range request.MultipartForm.File["files"] {
		table, err := readImportTable(fmt.Sprint(i), header)
		if err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	return tables
}

func TestSuggestCalculationsWithinOneFile(t *testing.T) {
	files := importUploads(t, namedXLSX{"Sales.xlsx", xlsxFixture(t, [][]interface{}{
		{"Quantity", "Unit Price", "Total", "With tax", "Label", "Grade", "Fixed"},
		{2, 5.5, "=A2*B2|11", "=(C2 + 1)*118%|14.16", "=A2&\"x\"|2x", "=IF(A2>1,1,0)|1", "=A2*$B$2|11"},
		{3, 1250.25, "=shared|3750.75", "=(C3+1)*118%|4427.065", "=A3&\"x\"|3x", "=IF(A3>1,1,0)|1", "=A3*$B$2|16.5"},
		{4, 10, "=shared|99", "=(C4+1)*118%|48.38", "=A4&\"x\"|4x", "=IF(A4>1,1,0)|1", "=A4*$B$2|22"},
		{nil, 7, "=shared|0", "=(C5+1)*118%|1.18", "=A5&\"x\"|x", "=IF(A5>1,1,0)|0", "=A5*$B$2|0"},
	}, "BC")})
	suggestions, links := suggestCalculations(files, nil)
	if len(links) != 0 || len(suggestions) != 5 {
		t.Fatalf("suggestions = %#v", suggestions)
	}
	want := map[string]string{"total": "quantity * unitPrice", "withTax": "(total + 1) * 1.18"}
	notes := map[string]string{"label": "textResult", "grade": "function", "fixed": "otherRow"}
	var calculations []ImportCalculation
	for _, suggestion := range suggestions {
		if suggestion.Equation != want[suggestion.Column] {
			t.Errorf("%s = %q", suggestion.Column, suggestion.Equation)
		}
		if note := notes[suggestion.Column]; note != "" && (suggestion.Note == nil || suggestion.Note.Code != note) {
			t.Errorf("%s note = %v", suggestion.Column, suggestion.Note)
		}
		if suggestion.Equation != "" {
			calculations = append(calculations, suggestion.ImportCalculation)
		}
	}
	if files[0].Columns[1].Type != "string" {
		t.Fatalf("money column should start as shown text: %v", files[0].Columns[1])
	}
	_, reports, err := calculateImport(calculations, files, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := reports[0]; r.Error != "" || r.Calculated != 3 || r.DifferenceCount != 1 || r.Differences[0] != (calculationDifference{4, "99", 40}) || r.BlockedCount != 1 || r.Blocked[0] != (calculationBlock{5, "empty", "Quantity"}) {
		t.Errorf("total report = %+v", r)
	}
	if r := reports[1]; r.Calculated != 3 || r.DifferenceCount != 0 || r.BlockedCount != 1 {
		t.Errorf("tax report = %+v", r)
	}

	imports, err := buildLinkedImport(ImportPlan{Calculations: calculations}, files, nil, "t", "p", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	last := imports[0].documents[3].(bson.M)
	if imports[0].documents[2].(bson.M)["total"] != float64(40) || last["total"] != float64(0) || imports[0].documents[1].(bson.M)["unitPrice"] != 1250.25 {
		t.Errorf("documents = %v", imports[0].documents)
	}
	if field := imports[0].fields[2]; field.Equation != "quantity * unitPrice" || field.Type != "float" {
		t.Errorf("field = %+v", field)
	}
}

func TestSuggestCalculationsThroughLookups(t *testing.T) {
	products := xlsxFixture(t, [][]interface{}{{"SKU", "Name", "Price"}, {"A", "Cup", 5}, {"B", "Mug", 6}, {"C", "Jar", 7.5}}, "C")
	for name, formula := range map[string]string{
		"VLOOKUP": "B%d*VLOOKUP(A%d,'[1]Sheet1'!$A$2:$C$4,3,FALSE)",
		"XLOOKUP": "B%d*_xlfn.XLOOKUP(A%d,[1]Sheet1!$A:$A,[1]Sheet1!$C:$C)",
	} {
		rows := [][]interface{}{{"Article", "Amount", "Total"}}
		for i, line := range []struct {
			sku           string
			amount, total float64
		}{{"B", 2, 12}, {"C", 2, 15}, {"A", 1, 5}} {
			rows = append(rows, []interface{}{line.sku, line.amount, fmt.Sprintf("="+formula+"|%v", i+2, i+2, line.total)})
		}
		files := importUploads(t, namedXLSX{"Lines.xlsx", xlsxFixture(t, rows, "", "file:///C:/My%20Files/Products.xlsx")}, namedXLSX{"Products.xlsx", products})
		suggestions, links := suggestCalculations(files, nil)
		if len(links) != 1 || links[0].Column != "article" || links[0].MatchBy != "sku" || links[0].ShowAs != "name" {
			t.Fatalf("%s links = %+v", name, links)
		}
		if len(suggestions) != 1 || suggestions[0].Equation != "amount * article.price" {
			t.Fatalf("%s suggestions = %+v %v", name, suggestions, suggestions[0].Note)
		}
		resolution, err := resolveLink(links[0], files[0], files[1])
		if err != nil {
			t.Fatal(err)
		}
		calculations := []ImportCalculation{suggestions[0].ImportCalculation}
		_, reports, err := calculateImport(calculations, files, nil, links, []linkResolution{resolution})
		if err != nil || reports[0].Error != "" || reports[0].Calculated != 3 || reports[0].DifferenceCount != 0 {
			t.Fatalf("%s report = %+v, %v", name, reports, err)
		}
	}

	// The looked-up file is not part of the upload.
	files := importUploads(t, namedXLSX{"Lines.xlsx", xlsxFixture(t, [][]interface{}{{"Article", "Total"}, {"A", "=VLOOKUP(A2,[1]Sheet1!A:C,3,0)|5"}}, "", "Prices.xlsx")})
	suggestions, _ := suggestCalculations(files, nil)
	if len(suggestions) != 1 || suggestions[0].Equation != "" || *suggestions[0].Note != (calculationNote{"missingFile", "Prices.xlsx"}) {
		t.Fatalf("missing file = %+v", suggestions)
	}
}

func TestTranslateFormulaKeepsItsMeaning(t *testing.T) {
	table := importFixture(t, "0", "Sales", []string{"Qty", "", "Price", "Net Sum"}, []string{"1", "x", "2", "3"})
	for formula, want := range map[string]string{
		"A2*C2":                           "qty * price",
		"-A2+(C2-1.50)/2":                 "- qty + (price - 1.5) / 2",
		"$A2*C2":                          "qty * price",
		"C2*18%":                          "price * 0.18",
		"Table1[[#This Row],[Net Sum]]*2": "netSum * 2",
		"A2*B2":                           "", "A3*C2": "", "A$2*C2": "", "A2:C2": "", "A2^2": "", "A2%": "", "SUM(A2:C2)": "", "Sheet2!A2*2": "", "'My Sheet'!A2": "", "A2=C2": "", "\"a\"": "", "Rate*A2": "", "A2**": "", "VLOOKUP(A2,Sheet2!A:C,3,0)": "", "VLOOKUP(A2,A:C,3)": "",
	} {
		got, _, note := table.translateFormula(cellFormula{text: formula, row: 2}, nil)
		if got != want || (note == nil) != (want != "") {
			t.Errorf("%s = %q (%v), want %q", formula, got, note, want)
		}
	}
	// Filled one column to the right: relative references move, $A stays.
	if got, _, _ := table.translateFormula(cellFormula{text: "$A2*C2", row: 2, shift: 1}, nil); got != "qty * netSum" {
		t.Errorf("shifted = %q", got)
	}
}

func TestShowsNumber(t *testing.T) {
	for _, pair := range [][2]string{{"$1,250.00", "1250"}, {"1.250,5 ₺", "1250.5"}, {"18%", "0.18"}, {"(3.33)", "-3.3333"}, {"3", "2.6"}, {"1E+20", "100000000000000000000"}, {"0.3", "0.30000000000000004"}} {
		if !showsNumber(pair[0], pair[1]) {
			t.Errorf("%s should show %s", pair[0], pair[1])
		}
	}
	for _, shown := range []string{"2026-01-02", "26-Dec", "01/02/2026", "Jan"} {
		if showsNumber(shown, "46024") {
			t.Errorf("%s is a date", shown)
		}
	}
}

func TestCalculationProblemsAreExplained(t *testing.T) {
	files := []*importTable{
		importFixture(t, "0", "Orders", []string{"Customer", "Qty", "Day", "Total", "Other"}, []string{"Ali", "2", "2026-01-02", "4", "1"}, []string{"Ece", "0", "2026-01-03", "0", "2"}),
		importFixture(t, "1", "Customers", []string{"Name", "Rate"}, []string{"Ali", "2"}, []string{"Ece", "n/a"}),
	}
	links := []ImportLink{{Source: "0", Column: "customer", Target: ImportLinkTarget{Kind: linkTargetFile, Key: "1"}, MatchBy: "name", ShowAs: "name"}}
	resolution, err := resolveLink(links[0], files[0], files[1])
	if err != nil {
		t.Fatal(err)
	}
	run := func(calculations ...ImportCalculation) []CalculationReport {
		t.Helper()
		_, reports, err := calculateImport(calculations, files, nil, links, []linkResolution{resolution})
		if err != nil {
			t.Fatal(err)
		}
		return reports
	}
	for equation, problem := range map[string]string{"": "not complete", "5": "at least one", "total * 2": "itself", "day * 2": "does not contain numbers", "customer * 2": "is a link", "qty.price": "not linked", "customer.missing": "no column", "nothing + 1": "no column"} {
		if got := run(ImportCalculation{"0", "total", equation})[0].Error; !strings.Contains(got, problem) {
			t.Errorf("%q: %q", equation, got)
		}
	}
	circle := run(ImportCalculation{"0", "total", "other + 1"}, ImportCalculation{"0", "other", "total + 1"})
	if !strings.Contains(circle[0].Error, "circle") || !strings.Contains(circle[1].Error, "circle") {
		t.Errorf("circle = %+v", circle)
	}
	if got := run(ImportCalculation{"0", "total", "qty * customer.rate"})[0]; got.Calculated != 1 || got.Blocked[0] != (calculationBlock{3, "text", "Customers.Rate"}) {
		t.Errorf("text in a linked file = %+v", got)
	}
	if got := run(ImportCalculation{"0", "total", "other / qty"})[0]; got.Blocked[0].Reason != "zero" {
		t.Errorf("division by zero = %+v", got)
	}
	if _, _, err := calculateImport([]ImportCalculation{{"0", "total", "qty"}, {"0", "total", "qty"}}, files, nil, links, []linkResolution{resolution}); err == nil {
		t.Error("the same column was calculated twice")
	}
}

// suggestAndImport follows the review screen: what matches Excel is switched
// on, everything else is imported as plain values.
func suggestAndImport(t *testing.T, uploads ...namedXLSX) ([]suggestedCalculation, []CalculationReport, map[string]bool, []bson.M) {
	t.Helper()
	analyze := func() ([]*importTable, []ImportLink, []suggestedCalculation, []ImportCalculation) {
		files := importUploads(t, uploads...)
		suggestions, links := suggestCalculations(files, nil)
		calculations := []ImportCalculation{}
		for _, suggestion := range suggestions {
			if suggestion.Equation != "" {
				calculations = append(calculations, suggestion.ImportCalculation)
			}
		}
		return files, links, suggestions, calculations
	}
	files, links, suggestions, calculations := analyze()
	var resolutions []linkResolution
	for _, link := range links {
		resolution, err := resolveLink(link, findImportTable(files, link.Source), linkTargetTable(link, files, nil))
		if err != nil {
			t.Fatal(err)
		}
		resolutions = append(resolutions, resolution)
	}
	_, reports, err := suggestCalculationReports(calculations, files, nil, links, resolutions)
	if err != nil {
		t.Fatal(err)
	}
	active := map[string]bool{}
	plan := ImportPlan{Links: links}
	for i, calculation := range calculations {
		if reports[i].matchesExcel() {
			active[calculation.Column] = true
			plan.Calculations = append(plan.Calculations, calculation)
		}
	}
	files, _, _, _ = analyze()
	imports, err := buildLinkedImport(plan, files, nil, "t", "p", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var documents []bson.M
	for _, item := range imports {
		if item.table.Key == "0" {
			for _, document := range item.documents {
				documents = append(documents, document.(bson.M))
			}
		}
	}
	return suggestions, reports, active, documents
}

func TestSuggestedCalculationsMatchWhatIsImported(t *testing.T) {
	// Net was typed over in row 3. Gross was saved before that, so it agrees
	// with a calculated Net but not with the plain Net that is imported.
	_, reports, active, documents := suggestAndImport(t, namedXLSX{"Sales.xlsx", xlsxFixture(t, [][]interface{}{
		{"Quantity", "Price", "Net", "Gross", "Double"},
		{1, 5, "=A2*B2|5", "=C2+1|6", "=C2*2|10"},
		{1, 7, "=A3*B3|17", "=C3+1|8", "=C3*2|34"},
	}, "")})
	if active["net"] || active["gross"] || !active["double"] {
		t.Errorf("active = %v, reports = %+v", active, reports)
	}
	if row := documents[1]; row["net"] != 17 || row["gross"] != 8 || row["double"] != float64(34) {
		t.Errorf("imported = %v", row)
	}
}

func TestMoneyDifferencesAreReported(t *testing.T) {
	for _, amount := range []float64{100, 100000, 25000000, 10000000000} {
		saved := fmt.Sprintf("%.2f", amount+0.05)
		_, reports, active, _ := suggestAndImport(t, namedXLSX{"Sales.xlsx", xlsxFixture(t, [][]interface{}{
			{"Quantity", "Price", "Total"}, {1, fmt.Sprintf("=%.0f|%.0f", amount, amount), "=A2*B2|" + saved},
		}, "")})
		if active["total"] {
			t.Errorf("%s was treated as %v: %+v", saved, amount, reports)
		}
	}
	// The way Excel stores decimals is not a difference.
	_, reports, active, _ := suggestAndImport(t, namedXLSX{"Sales.xlsx", xlsxFixture(t, [][]interface{}{
		{"Net", "Paid", "VAT", "Balance"},
		{1766, 2119.2, "=A2*20%|353.20000000000005", "=A2+C2-B2|4.5474735088646412E-13"},
		{1000000.1, 1000000, "=A3*20%|200000.02000000002", "=A3+C3-B3|200000.11999999988"},
	}, "")})
	if !active["vat"] || !active["balance"] {
		t.Errorf("rounding noise reported: %+v", reports)
	}
}

func TestLookupRangesKeepTheirRows(t *testing.T) {
	products := namedXLSX{"Products.xlsx", xlsxFixture(t, [][]interface{}{{"SKU", "Name", "Price"}, {"A", "Cup", 5}, {"B", "Mug", 6}, {"C", "Jar", 7}}, "")}
	run := func(formulas ...string) suggestedCalculation {
		t.Helper()
		rows := [][]interface{}{{"SKU", "Cost"}}
		for i, formula := range formulas {
			rows = append(rows, []interface{}{string(rune('A' + i)), formula})
		}
		suggestions, _, _, _ := suggestAndImport(t, namedXLSX{"Lines.xlsx", xlsxFixture(t, rows, "", "Products.xlsx")}, products)
		return suggestions[0]
	}
	for _, formula := range []string{
		"=VLOOKUP(A2,[1]Sheet1!$A$3:$C$3,3,0)|", // row 2 is outside
		"=VLOOKUP(A2,[1]Sheet1!$A$2:$C$3,3,0)|", // row 4 is outside
		"=_xlfn.XLOOKUP(A2,[1]Sheet1!$A$3:$A$4,[1]Sheet1!$C$3:$C$4)|",
		"=_xlfn.XLOOKUP(A2,[1]Sheet1!$A$2:$A$4,[1]Sheet1!$C$1:$C$3)|", // rows do not line up
	} {
		if got := run(formula); got.Equation != "" || got.Note == nil {
			t.Errorf("%s became %q", formula, got.Equation)
		}
	}
	for _, formula := range []string{"=VLOOKUP(A2,[1]Sheet1!$A$2:$C$4,3,0)|5", "=VLOOKUP(A2,[1]Sheet1!A1:C99,3,0)|5", "=_xlfn.XLOOKUP(A2,[1]Sheet1!$A$2:$A$4,[1]Sheet1!$C$2:$C$4)|5"} {
		if got := run(formula); got.Equation != "sku.price" {
			t.Errorf("%s became %q (%v)", formula, got.Equation, got.Note)
		}
	}
	// Filled down without $, the range slides away from the first rows.
	for name, formulas := range map[string][]string{
		"typed":  {"=VLOOKUP(A2,[1]Sheet1!A2:C4,3,0)|5", "=VLOOKUP(A3,[1]Sheet1!A3:C5,3,0)|6", "=VLOOKUP(A4,[1]Sheet1!A4:C6,3,0)|7"},
		"shared": {"=VLOOKUP(A2,[1]Sheet1!A2:C4,3,0)|5", "=shared|6", "=shared|7"},
	} {
		if got := run(formulas...); got.Equation != "" || got.Note == nil || got.Note.Code != "partialRange" {
			t.Errorf("%s sliding range became %q (%v)", name, got.Equation, got.Note)
		}
	}
	// Filled one column to the right, A:C becomes B:D.
	lines := importUploads(t, namedXLSX{"Lines.xlsx", xlsxFixture(t, [][]interface{}{{"SKU", "Cost"}, {"A", 1}}, "", "Products.xlsx")}, products)
	if got, _, note := lines[0].translateFormula(cellFormula{text: "VLOOKUP($A2,[1]Sheet1!A:B,2,0)", row: 2, shift: 1}, lines); got != "" && got != "sku.price" || note == nil && got == "sku.name" {
		t.Errorf("shifted range = %q (%v)", got, note)
	}
}

func TestRowsWithoutAnExcelResultAreCounted(t *testing.T) {
	_, reports, _, _ := suggestAndImport(t, namedXLSX{"Sales.xlsx", xlsxFixture(t, [][]interface{}{{"A", "B"}, {1, "=A2*2|2"}, {2, "=A3*2|"}}, "")})
	if len(reports) != 1 || reports[0].UncomparedCount != 1 || reports[0].Calculated != 2 {
		t.Errorf("reports = %+v", reports)
	}
	// Row 4 has another formula and no result that could reveal it.
	suggestions, _, _, _ := suggestAndImport(t, namedXLSX{"Sales.xlsx", xlsxFixture(t, [][]interface{}{{"A", "B"}, {1, "=A2*2|2"}, {2, "=A3*2|4"}, {3, "=A4*3|"}}, "")})
	if suggestions[0].Equation != "" || suggestions[0].Note.Code != "mixed" {
		t.Errorf("suggestion = %+v", suggestions[0])
	}
}

func TestExcelDigits(t *testing.T) {
	for stored, want := range map[string]string{"419.09999999999997": "419.1", "935.90399999999988": "935.904", "0.30000000000000004": "0.3",
		"349.25": "349.25", "-1275.8999999999999": "-1275.9", "123456789012345": "123456789012345", "text": "text"} {
		if got := excelDigits(stored); got != want {
			t.Errorf("%s = %s, want %s", stored, got, want)
		}
	}
}
