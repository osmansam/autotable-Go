package controllers

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"github.com/xuri/excelize/v2"
)

const maxCalculationExamples = 20

// ImportCalculation keeps a column calculated after the import.
type ImportCalculation struct {
	Source   string `json:"source"`
	Column   string `json:"column"`
	Equation string `json:"equation"`
}

// suggestedCalculation describes a column that contains Excel formulas. A note
// says why the formula itself could not be translated.
type suggestedCalculation struct {
	ImportCalculation
	Formula    string           `json:"formula"`
	TextResult bool             `json:"textResult"`
	Note       *calculationNote `json:"note,omitempty"`
}

// calculationNote is a code, so the panel can word and translate it.
type calculationNote struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

func (note *calculationNote) Error() string { return note.Code + " " + note.Detail }

type calculationDifference struct {
	Row        int     `json:"row"`
	Excel      string  `json:"excel"`
	Calculated float64 `json:"calculated"`
}

type calculationBlock struct {
	Row    int    `json:"row"`
	Reason string `json:"reason"` // empty, text, unlinked or zero
	Column string `json:"column,omitempty"`
}

// CalculationReport compares AutoTable's results with the ones saved in Excel.
type CalculationReport struct {
	Total           int                     `json:"total"`
	Calculated      int                     `json:"calculated"`
	DifferenceCount int                     `json:"differenceCount"`
	BlockedCount    int                     `json:"blockedCount"`
	UncomparedCount int                     `json:"uncomparedCount"` // calculated, but Excel saved no result
	Differences     []calculationDifference `json:"differences"`
	Blocked         []calculationBlock      `json:"blocked"`
	Error           string                  `json:"error,omitempty"`
}

// cellFormula is a formula as written in cell (row, col). Excel stores a
// filled-down formula once, so shift and down say how far this cell is from it.
type cellFormula struct {
	text  string
	row   int
	shift int
	down  int
}

// sheetCells holds what GetRows does not give: unformatted numbers and
// formulas. Rows are Excel row numbers and columns start at 0.
type sheetCells struct {
	sheet    string
	external []string // file names behind [1], [2], ...
	numbers  map[int]map[int]string
	formulas map[int]map[int]cellFormula
}

func openSheetCells(file *multipart.FileHeader, maxRow int) (*sheetCells, error) {
	opened, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer opened.Close()
	archive, err := zip.NewReader(opened, file.Size)
	if err != nil {
		return nil, err
	}
	return readSheetCells(archive, maxRow)
}

func readSheetCells(archive *zip.Reader, maxRow int) (*sheetCells, error) {
	read := func(name string) ([]byte, error) {
		for _, entry := range archive.File {
			if strings.EqualFold(strings.TrimPrefix(entry.Name, "/"), name) {
				reader, err := entry.Open()
				if err != nil {
					return nil, err
				}
				defer reader.Close()
				return io.ReadAll(io.LimitReader(reader, maxExcelUnzipBytes))
			}
		}
		return nil, fmt.Errorf("%s is missing", name)
	}
	relations := func(part string) map[string]string {
		var document struct {
			Items []struct {
				ID     string `xml:"Id,attr"`
				Target string `xml:"Target,attr"`
			} `xml:"Relationship"`
		}
		targets := map[string]string{}
		if raw, err := read(path.Join(path.Dir(part), "_rels", path.Base(part)+".rels")); err == nil && xml.Unmarshal(raw, &document) == nil {
			for _, item := range document.Items {
				targets[item.ID] = item.Target
			}
		}
		return targets
	}
	locate := func(target string) string {
		if strings.HasPrefix(target, "/") {
			return strings.TrimPrefix(target, "/")
		}
		return path.Join("xl", target)
	}

	const workbookPart = "xl/workbook.xml"
	raw, err := read(workbookPart)
	if err != nil {
		return nil, err
	}
	var workbook struct {
		Sheets []struct {
			Name     string `xml:"name,attr"`
			Relation string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
		External []struct {
			Relation string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"externalReferences>externalReference"`
	}
	if err := xml.Unmarshal(raw, &workbook); err != nil {
		return nil, err
	}
	targets := relations(workbookPart)
	if len(workbook.Sheets) == 0 || targets[workbook.Sheets[0].Relation] == "" {
		return nil, fmt.Errorf("the first sheet could not be located")
	}
	cells := &sheetCells{sheet: workbook.Sheets[0].Name, numbers: map[int]map[int]string{}, formulas: map[int]map[int]cellFormula{}}
	for _, item := range workbook.External {
		name := ""
		part := locate(targets[item.Relation])
		var link struct {
			Book struct {
				Relation string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
			} `xml:"externalBook"`
		}
		if raw, err := read(part); err == nil && xml.Unmarshal(raw, &link) == nil {
			name = relations(part)[link.Book.Relation]
			if decoded, err := url.PathUnescape(name); err == nil {
				name = decoded
			}
			name = path.Base(strings.ReplaceAll(name, "\\", "/"))
		}
		cells.external = append(cells.external, name)
	}
	sheet, err := read(locate(targets[workbook.Sheets[0].Relation]))
	if err != nil {
		return nil, err
	}
	return cells, cells.parse(sheet, maxRow)
}

func (cells *sheetCells) parse(sheet []byte, maxRow int) error {
	type sharedFormula struct {
		text     string
		row, col int
	}
	shared := map[string]sharedFormula{}
	decoder := xml.NewDecoder(bytes.NewReader(sheet))
	row, col := 0, -1
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "row":
			row, col = row+1, -1
			for _, attribute := range start.Attr {
				if attribute.Name.Local == "r" {
					if number, err := strconv.Atoi(attribute.Value); err == nil {
						row = number
					}
				}
			}
			if row > maxRow {
				return nil
			}
		case "c":
			var cell struct {
				Ref     string `xml:"r,attr"`
				Type    string `xml:"t,attr"`
				Value   string `xml:"v"`
				Formula *struct {
					Text   string `xml:",chardata"`
					Type   string `xml:"t,attr"`
					Shared string `xml:"si,attr"`
				} `xml:"f"`
			}
			if err := decoder.DecodeElement(&cell, &start); err != nil {
				return err
			}
			col++
			if column, _, err := excelize.CellNameToCoordinates(cell.Ref); err == nil {
				col = column - 1
			}
			if (cell.Type == "" || cell.Type == "n") && isNumeric(cell.Value) {
				if cells.numbers[col] == nil {
					cells.numbers[col] = map[int]string{}
				}
				cells.numbers[col][row] = strings.TrimSpace(cell.Value)
			}
			if cell.Formula == nil {
				continue
			}
			formula := cellFormula{text: strings.TrimSpace(cell.Formula.Text), row: row}
			if cell.Formula.Type == "shared" {
				if formula.text != "" {
					shared[cell.Formula.Shared] = sharedFormula{formula.text, row, col}
				} else if master, ok := shared[cell.Formula.Shared]; ok {
					formula = cellFormula{text: master.text, row: master.row, shift: col - master.col, down: row - master.row}
				}
			}
			if cells.formulas[col] == nil {
				cells.formulas[col] = map[int]cellFormula{}
			}
			cells.formulas[col][row] = formula
		}
	}
}

// loadCells reads a file's formulas once. A workbook whose parts cannot be
// located still imports as plain values.
func (table *importTable) loadCells() *sheetCells {
	if table.cells == nil {
		table.cells = &sheetCells{}
		if table.upload != nil && len(table.Records) > 0 {
			if cells, err := openSheetCells(table.upload, recordRow(table.Records[len(table.Records)-1])); err == nil {
				table.cells = cells
			}
		}
	}
	return table.cells
}

func recordRow(record importRecord) int {
	row, _ := strconv.Atoi(strings.TrimPrefix(record.Ref, "row:"))
	return row
}

func (table *importTable) position(column string) int {
	for position, name := range table.positions {
		if name == column {
			return position
		}
	}
	return -1
}

// useNumbers replaces shown text such as "$1,250.00" with the number behind
// it. Only columns used in a calculation change, and dates stay dates.
func (table *importTable) useNumbers(name string) {
	numbers := table.loadCells().numbers[table.position(name)]
	if len(numbers) == 0 {
		return
	}
	for _, record := range table.Records {
		if number, ok := numbers[recordRow(record)]; ok && !showsNumber(record.Values[name], number) {
			return
		}
	}
	var samples []string
	for _, record := range table.Records {
		if number, ok := numbers[recordRow(record)]; ok {
			record.Values[name] = excelDigits(number)
		}
		if value := record.Values[name]; value != "" {
			samples = append(samples, value)
		}
	}
	for i := range table.Columns {
		if table.Columns[i].Name == name {
			table.Columns[i].Type = importColumnType(samples)
		}
	}
}

// excelDigits drops the noise behind stored numbers: Excel shows
// 419.09999999999997 as 419.1, because it works with 15 digits.
func excelDigits(stored string) string {
	number, err := strconv.ParseFloat(stored, 64)
	if err != nil || len(stored) <= 15 {
		return stored
	}
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(number, 'g', 15, 64), 64)
	return strconv.FormatFloat(rounded, 'f', -1, 64)
}

// showsNumber tells "1,250.00", "₺5" or "18%" (all fine) from a date, whose
// digits have nothing to do with the stored number.
func showsNumber(shown, stored string) bool {
	number, err := strconv.ParseFloat(stored, 64)
	if err != nil {
		return false
	}
	if shown == "" {
		return true
	}
	if value, err := strconv.ParseFloat(strings.TrimSpace(shown), 64); err == nil {
		return math.Abs(value-number) <= 0.5+math.Abs(number)*1e-9
	}
	var digits strings.Builder
	for _, r := range shown {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	whole, err := strconv.ParseFloat(digits.String(), 64)
	if err != nil {
		return false
	}
	number = math.Abs(number)
	if strings.Contains(shown, "%") {
		number *= 100
	}
	for decimals := 0; decimals <= 10; decimals++ {
		unit := math.Pow(10, -float64(decimals))
		if math.Abs(whole*unit-number) <= unit*0.5000001+number*1e-12 {
			return true
		}
	}
	return false
}

// lookupRequest is a VLOOKUP or XLOOKUP into another uploaded file.
type lookupRequest struct {
	column     string // in the file with the formula
	file       string
	matchBy    int
	value      int
	valueField string
	target     string
}

var (
	formulaNumber     = regexp.MustCompile(`^(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?(%?)`)
	formulaCell       = regexp.MustCompile(`^(\$?)([A-Z]{1,3})(\$?)(\d+)`)
	formulaTableCell  = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_.]*\[\[#This Row\],\[([^\[\]]+)\]\]`)
	formulaFunction   = regexp.MustCompile(`^(?:_xlfn\.)?([A-Z][A-Z0-9.]*)\(`)
	formulaOtherSheet = regexp.MustCompile(`^('[^']+'|[\p{L}_\[][\p{L}\p{N}_.\[\]]*)!`)
	lookupRange       = regexp.MustCompile(`^(?:'((?:[^']|'')+)'|([^'!]+))!(\$?)([A-Z]{1,3})(\$?)(\d*):(\$?)([A-Z]{1,3})(\$?)(\d*)$`)
	lookupBook        = regexp.MustCompile(`^\[(\d+)\](.*)$`)
)

func columnIndex(letters string) int {
	number, err := excelize.ColumnNameToNumber(letters)
	if err != nil {
		return -1
	}
	return number - 1
}

// cellColumn returns the field behind a reference to the formula's own row.
func (table *importTable) cellColumn(match []string, formula cellFormula) (string, *calculationNote) {
	row, _ := strconv.Atoi(match[4])
	if match[3] == "$" || row != formula.row {
		return "", &calculationNote{Code: "otherRow", Detail: match[0]}
	}
	index := columnIndex(match[2])
	if match[1] == "" {
		index += formula.shift
	}
	name, ok := table.positions[index]
	if !ok {
		return "", &calculationNote{Code: "noHeader", Detail: match[0]}
	}
	return name, nil
}

// translateFormula turns B2*C2 into quantity * price. It gives up with a note
// rather than change the meaning of a formula.
func (table *importTable) translateFormula(formula cellFormula, files []*importTable) (string, []lookupRequest, *calculationNote) {
	rest := formula.text
	if rest == "" {
		return "", nil, &calculationNote{Code: "unsupported"}
	}
	var parts []string
	var lookups []lookupRequest
	for rest != "" {
		if rest[0] == ' ' || rest[0] == '\n' || rest[0] == '\r' || rest[0] == '\t' {
			rest = rest[1:]
			continue
		}
		if strings.IndexByte("+-*/()", rest[0]) >= 0 {
			parts = append(parts, rest[:1])
			rest = rest[1:]
			continue
		}
		if match := formulaNumber.FindStringSubmatch(rest); match != nil {
			number, err := strconv.ParseFloat(match[1]+match[2], 64)
			if err != nil {
				return "", nil, &calculationNote{Code: "unsupported"}
			}
			if match[3] != "" {
				number, _ = strconv.ParseFloat(strconv.FormatFloat(number/100, 'g', 15, 64), 64)
			}
			parts = append(parts, strconv.FormatFloat(number, 'f', -1, 64))
			rest = rest[len(match[0]):]
			continue
		}
		if match := formulaTableCell.FindStringSubmatch(rest); match != nil {
			name := ""
			for _, column := range table.Columns {
				if strings.EqualFold(column.Label, strings.TrimSpace(match[1])) {
					name = column.Name
					break
				}
			}
			if name == "" {
				return "", nil, &calculationNote{Code: "noHeader", Detail: match[1]}
			}
			parts = append(parts, name)
			rest = rest[len(match[0]):]
			continue
		}
		if match := formulaFunction.FindStringSubmatch(rest); match != nil {
			if match[1] != "VLOOKUP" && match[1] != "XLOOKUP" {
				return "", nil, &calculationNote{Code: "function", Detail: match[1]}
			}
			arguments, length := formulaArguments(rest[len(match[0]):])
			request, note := table.translateLookup(match[1], arguments, formula, files)
			if note != nil {
				return "", nil, note
			}
			lookups = append(lookups, request)
			parts = append(parts, request.column+"."+request.valueField)
			rest = rest[len(match[0])+length:]
			continue
		}
		if formulaOtherSheet.MatchString(rest) {
			return "", nil, &calculationNote{Code: "otherSheet"}
		}
		if match := formulaCell.FindStringSubmatch(rest); match != nil {
			after := rest[len(match[0]):]
			if after != "" && strings.ContainsAny(after[:1], ":!([_") {
				return "", nil, &calculationNote{Code: "unsupported"}
			}
			name, note := table.cellColumn(match, formula)
			if note != nil {
				return "", nil, note
			}
			parts = append(parts, name)
			rest = after
			continue
		}
		return "", nil, &calculationNote{Code: "unsupported"}
	}
	equation := strings.NewReplacer("( ", "(", " )", ")").Replace(strings.Join(parts, " "))
	if _, err := utils.ParseEquationReferences(equation); err != nil {
		return "", nil, &calculationNote{Code: "unsupported"}
	}
	return equation, lookups, nil
}

// formulaArguments splits "A2,[1]Sheet1!A:C,3,FALSE)..." and returns the length
// including the closing bracket.
func formulaArguments(text string) ([]string, int) {
	depth, start := 0, 0
	quoted := false
	var arguments []string
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '\'':
			quoted = !quoted
		case quoted:
		case text[i] == '(' || text[i] == '[':
			depth++
		case (text[i] == ')' || text[i] == ']') && depth > 0:
			depth--
		case text[i] == ',' && depth == 0, text[i] == ')':
			arguments = append(arguments, strings.TrimSpace(text[start:i]))
			start = i + 1
			if text[i] == ')' {
				return arguments, i + 1
			}
		}
	}
	return nil, len(text)
}

// lookupArea is the block a lookup searches, as seen from the formula's cell.
type lookupArea struct {
	sheet                   string
	firstColumn, lastColumn int
	firstRow, lastRow       int
}

func parseLookupArea(argument string, formula cellFormula) (lookupArea, bool) {
	match := lookupRange.FindStringSubmatch(argument)
	if match == nil || (match[6] == "") != (match[10] == "") {
		return lookupArea{}, false
	}
	column := func(fixed, letters string) int {
		index := columnIndex(letters)
		if fixed == "" {
			index += formula.shift
		}
		return index
	}
	area := lookupArea{sheet: firstNonEmpty(strings.ReplaceAll(match[1], "''", "'"), match[2]),
		firstColumn: column(match[3], match[4]), lastColumn: column(match[7], match[8]), firstRow: 1, lastRow: math.MaxInt}
	if match[6] != "" {
		row := func(fixed, digits string) int {
			number, _ := strconv.Atoi(digits)
			if fixed == "" {
				number += formula.down
			}
			return number
		}
		area.firstRow, area.lastRow = row(match[5], match[6]), row(match[9], match[10])
	}
	return area, area.firstColumn >= 0 && area.firstColumn <= area.lastColumn && area.firstRow <= area.lastRow
}

// translateLookup accepts only exact lookups into a file in the same upload.
func (table *importTable) translateLookup(name string, arguments []string, formula cellFormula, files []*importTable) (lookupRequest, *calculationNote) {
	request := lookupRequest{}
	unsupported := &calculationNote{Code: "function", Detail: name}
	if name == "VLOOKUP" && (len(arguments) != 4 || arguments[3] != "0" && !strings.EqualFold(arguments[3], "FALSE")) || name == "XLOOKUP" && len(arguments) != 3 {
		return request, unsupported
	}
	if match := formulaTableCell.FindStringSubmatch(arguments[0]); match != nil && len(match[0]) == len(arguments[0]) {
		for _, column := range table.Columns {
			if strings.EqualFold(column.Label, strings.TrimSpace(match[1])) {
				request.column = column.Name
			}
		}
	} else if match := formulaCell.FindStringSubmatch(arguments[0]); match != nil && len(match[0]) == len(arguments[0]) {
		column, note := table.cellColumn(match, formula)
		if note != nil {
			return request, note
		}
		request.column = column
	}
	if request.column == "" {
		return request, unsupported
	}

	area, ok := parseLookupArea(arguments[1], formula)
	if !ok {
		return request, unsupported
	}
	request.matchBy = area.firstColumn
	if name == "VLOOKUP" {
		offset, err := strconv.Atoi(arguments[2])
		if err != nil || offset < 1 || area.firstColumn+offset-1 > area.lastColumn {
			return request, unsupported
		}
		request.value = area.firstColumn + offset - 1
	} else {
		values, ok := parseLookupArea(arguments[2], formula)
		if !ok || values.sheet != area.sheet || values.firstRow != area.firstRow || values.lastRow != area.lastRow ||
			area.firstColumn != area.lastColumn || values.firstColumn != values.lastColumn {
			return request, unsupported
		}
		request.value = values.firstColumn
	}

	book := lookupBook.FindStringSubmatch(area.sheet)
	if book == nil {
		return request, &calculationNote{Code: "otherSheet"}
	}
	number, _ := strconv.Atoi(book[1])
	if external := table.loadCells().external; number >= 1 && number <= len(external) {
		request.file = external[number-1]
	}
	for _, file := range files {
		if request.file == "" || !strings.EqualFold(file.FileName, request.file) {
			continue
		}
		if cells := file.loadCells(); cells.sheet != book[2] {
			return request, &calculationNote{Code: "otherSheet"}
		}
		// A link looks at every record, so the range has to as well.
		first, last := recordRow(file.Records[0]), recordRow(file.Records[len(file.Records)-1])
		if area.firstRow > first || area.lastRow < last {
			return request, &calculationNote{Code: "partialRange", Detail: request.file}
		}
		if file.positions[request.matchBy] == "" || file.positions[request.value] == "" {
			return request, &calculationNote{Code: "noHeader", Detail: request.file}
		}
		request.target, request.valueField = file.Key, file.positions[request.value]
		return request, nil
	}
	return request, &calculationNote{Code: "missingFile", Detail: request.file}
}

// suggestCalculations finds columns filled with one formula. A lookup into
// another file is the best evidence for a link, so it adds a missing one.
func suggestCalculations(files []*importTable, links []ImportLink) ([]suggestedCalculation, []ImportLink) {
	suggestions := []suggestedCalculation{}
	for _, table := range files {
		cells := table.loadCells()
		for _, column := range append([]importColumn{}, table.Columns...) {
			position := table.position(column.Name)
			formulas := cells.formulas[position]
			type group struct {
				count    int
				unsaved  int // rows without a saved result to compare with
				equation string
				text     string
				lookups  []lookupRequest
				note     *calculationNote
			}
			groups := map[string]*group{}
			var best *group
			found, filled, numeric := 0, 0, 0
			for _, record := range table.Records {
				row := recordRow(record)
				formula, ok := formulas[row]
				if ok || record.Values[column.Name] != "" {
					filled++
				}
				if !ok {
					continue
				}
				found++
				if _, ok := cells.numbers[position][row]; ok || record.Values[column.Name] == "" {
					numeric++
				}
				equation, lookups, note := table.translateFormula(formula, files)
				key := equation
				if note != nil {
					key = "\x00" + note.Error()
				}
				if groups[key] == nil {
					groups[key] = &group{equation: equation, text: "=" + formula.text, lookups: lookups, note: note}
				}
				groups[key].count++
				if record.Values[column.Name] == "" {
					groups[key].unsaved++
				}
				if best == nil || groups[key].count > best.count {
					best = groups[key]
				}
			}
			// One total under a list does not make the column calculated.
			if best == nil || found*2 < filled {
				continue
			}
			suggestion := suggestedCalculation{ImportCalculation: ImportCalculation{Source: table.Key, Column: column.Name, Equation: best.equation},
				Formula: best.text, Note: best.note, TextResult: numeric == 0}
			unchecked := 0
			for _, other := range groups {
				if other != best {
					unchecked += other.unsaved
				}
			}
			// A different formula is caught by comparing its result. Without a
			// result it would go unnoticed.
			if best.count*2 < filled || unchecked > 0 {
				suggestion.Equation, suggestion.Note = "", &calculationNote{Code: "mixed"}
			}
			if suggestion.TextResult {
				suggestion.Equation, suggestion.Note = "", &calculationNote{Code: "textResult"}
			}
			if suggestion.Equation != "" {
				for _, lookup := range best.lookups {
					next, ok := linkForLookup(table, lookup, files, links)
					if !ok {
						suggestion.Equation, suggestion.Note = "", &calculationNote{Code: "lookupLink", Detail: lookup.file}
						break
					}
					links = next
				}
			}
			suggestions = append(suggestions, suggestion)
		}
	}
	return suggestions, links
}

func linkForLookup(table *importTable, lookup lookupRequest, files []*importTable, links []ImportLink) ([]ImportLink, bool) {
	target := findImportTable(files, lookup.target)
	for _, link := range links {
		if link.Source == table.Key && link.Column == lookup.column {
			return links, link.Target.Kind == linkTargetFile && link.Target.Key == lookup.target && !link.Multiple
		}
	}
	matchBy := target.positions[lookup.matchBy]
	link := ImportLink{Source: table.Key, Column: lookup.column, Target: ImportLinkTarget{Kind: linkTargetFile, Key: lookup.target}, MatchBy: matchBy, ShowAs: displayColumn(target, matchBy)}
	next := append(append([]ImportLink{}, links...), link)
	if validateLinks(next, files, nil) != nil {
		// Links to existing collections are checked separately.
		if _, err := orderLinkedTables(files, next); err != nil {
			return links, false
		}
	}
	return next, true
}

func linkFor(links []ImportLink, source, column string) (int, bool) {
	for i, link := range links {
		if link.Source == source && link.Column == column {
			return i, true
		}
	}
	return -1, false
}

// useCalculationNumbers prepares every column the calculations read or fill.
// Columns that take part in a link keep their text, because it is matched.
func useCalculationNumbers(calculations []ImportCalculation, files []*importTable, links []ImportLink) {
	matched := map[string]bool{}
	for _, link := range links {
		matched[link.Source+"\x00"+link.Column] = true
		tie := link.TieBreaker
		if tie != nil {
			matched[link.Source+"\x00"+tie.Column] = true
		}
		if link.Target.Kind == linkTargetFile {
			matched[link.Target.Key+"\x00"+link.MatchBy] = true
			if tie != nil {
				matched[link.Target.Key+"\x00"+tie.MatchBy] = true
			}
		}
	}
	use := func(table *importTable, column string) {
		if table != nil && !matched[table.Key+"\x00"+column] {
			table.useNumbers(column)
		}
	}
	for _, calculation := range calculations {
		source := findImportTable(files, calculation.Source)
		use(source, calculation.Column)
		references, _ := utils.ParseEquationReferences(calculation.Equation)
		for _, reference := range references {
			if reference.Object == "" {
				use(source, reference.Field)
			} else if i, ok := linkFor(links, calculation.Source, reference.Object); ok && links[i].Target.Kind == linkTargetFile {
				use(findImportTable(files, links[i].Target.Key), reference.Field)
			}
		}
	}
}

func checkCalculation(calculation ImportCalculation, files, existing []*importTable, links []ImportLink, calculated map[string]bool) error {
	source := findImportTable(files, calculation.Source)
	if _, linked := linkFor(links, calculation.Source, calculation.Column); linked {
		return fmt.Errorf("this column is a link, so it cannot be calculated")
	}
	references, err := utils.ParseEquationReferences(calculation.Equation)
	if err != nil {
		return err
	}
	if len(references) == 0 {
		return fmt.Errorf("the calculation must use at least one column")
	}
	usable := func(table *importTable, name string) error {
		column, ok := table.column(name)
		if !ok {
			return fmt.Errorf("%q has no column %q", table.DisplayName, name)
		}
		switch column.Type {
		case "int", "float", "string", "decimal", "autoIncrementId":
			return nil
		}
		return fmt.Errorf("%q does not contain numbers", column.Label)
	}
	for _, reference := range references {
		if reference.Object == "" {
			if reference.Field == calculation.Column {
				return fmt.Errorf("a column cannot be calculated from itself")
			}
			if err := usable(source, reference.Field); err != nil {
				return err
			}
			if _, linked := linkFor(links, source.Key, reference.Field); linked {
				return fmt.Errorf("%q is a link; add the column you need, such as %s.price", reference.Field, reference.Field)
			}
			continue
		}
		i, linked := linkFor(links, source.Key, reference.Object)
		if !linked {
			return fmt.Errorf("%q is not linked to another collection", reference.Object)
		}
		if links[i].Multiple {
			return fmt.Errorf("%q can link to several records, so it has no single value", reference.Object)
		}
		target := linkTargetTable(links[i], files, existing)
		if err := usable(target, reference.Field); err != nil {
			return err
		}
		if target.Kind == linkTargetFile {
			if _, linked := linkFor(links, target.Key, reference.Field); linked {
				return fmt.Errorf("%q is itself a link, so it has no value to calculate with", reference.Field)
			}
			if target.Key == source.Key && calculated[target.Key+"\x00"+reference.Field] {
				return fmt.Errorf("%q cannot be read from another calculated row of the same file", reference.Field)
			}
		}
	}
	return nil
}

// sameNumber ignores only what is lost by storing decimals in 15 digits. Even
// one cent on a billion is a difference.
func sameNumber(saved, calculated, scale float64) bool {
	scale = math.Max(scale, math.Max(math.Abs(saved), math.Abs(calculated)))
	return math.Abs(saved-calculated) <= scale*5e-14
}

type calculatedCell struct {
	value float64
	ok    bool
}

// calculateImport works out every calculation as it will be worked out when a
// record is edited later. Results are kept per file, column and row.
func calculateImport(calculations []ImportCalculation, files, existing []*importTable, links []ImportLink, resolutions []linkResolution) (map[string][]calculatedCell, []CalculationReport, error) {
	return runCalculations(calculations, files, existing, links, resolutions, false)
}

// suggestCalculationReports checks suggestions that are not confirmed yet. One
// that disagrees with Excel stays off, so later calculations must be checked
// with Excel's values for it: those are what would be imported.
func suggestCalculationReports(calculations []ImportCalculation, files, existing []*importTable, links []ImportLink, resolutions []linkResolution) (map[string][]calculatedCell, []CalculationReport, error) {
	return runCalculations(calculations, files, existing, links, resolutions, true)
}

func (report CalculationReport) matchesExcel() bool {
	return report.Error == "" && report.DifferenceCount == 0 && report.BlockedCount == 0
}

func runCalculations(calculations []ImportCalculation, files, existing []*importTable, links []ImportLink, resolutions []linkResolution, onlyMatching bool) (map[string][]calculatedCell, []CalculationReport, error) {
	results := map[string][]calculatedCell{}
	reports := make([]CalculationReport, len(calculations))
	planned := map[string]int{}
	calculated := map[string]bool{}
	for i, calculation := range calculations {
		reports[i] = CalculationReport{Differences: []calculationDifference{}, Blocked: []calculationBlock{}}
		source := findImportTable(files, calculation.Source)
		if source == nil {
			return nil, nil, fmt.Errorf("a calculation refers to a file that was not uploaded")
		}
		if _, ok := source.column(calculation.Column); !ok {
			return nil, nil, fmt.Errorf("%q has no column %q", source.DisplayName, calculation.Column)
		}
		key := calculation.Source + "\x00" + calculation.Column
		if calculated[key] {
			return nil, nil, fmt.Errorf("the column %q is calculated twice", calculation.Column)
		}
		calculated[key] = true
		planned[key] = i
	}
	useCalculationNumbers(calculations, files, links)
	fields := map[string][]models.Field{}
	for i, calculation := range calculations {
		if err := checkCalculation(calculation, files, existing, links, calculated); err != nil {
			reports[i].Error = err.Error()
			continue
		}
		fields[calculation.Source] = append(fields[calculation.Source], models.Field{Name: calculation.Column, Equation: calculation.Equation})
	}
	order, err := orderLinkedTables(files, links)
	if err != nil {
		return nil, nil, err
	}
	for _, key := range order {
		source := findImportTable(files, key)
		ordered, circular := utils.OrderEquationFields(fields[key])
		if circular != "" {
			for _, field := range ordered {
				reports[planned[key+"\x00"+field.Name]].Error = "calculations cannot depend on each other in a circle"
			}
			continue
		}
		for _, field := range ordered {
			report := &reports[planned[key+"\x00"+field.Name]]
			cells := calculateColumn(field, source, files, existing, links, resolutions, results, report)
			if !onlyMatching || report.matchesExcel() {
				results[key+"\x00"+field.Name] = cells
			}
		}
	}
	return results, reports, nil
}

func calculateColumn(field models.Field, source *importTable, files, existing []*importTable, links []ImportLink, resolutions []linkResolution, results map[string][]calculatedCell, report *CalculationReport) []calculatedCell {
	type input struct {
		reference utils.EquationReference
		table     *importTable
		column    importColumn
		computed  []calculatedCell
		link      int
		records   map[string]int
	}
	var inputs []input
	references, _ := utils.ParseEquationReferences(field.Equation)
	for _, reference := range references {
		item := input{reference: reference, table: source, link: -1}
		if reference.Object != "" {
			item.link, _ = linkFor(links, source.Key, reference.Object)
			item.table = linkTargetTable(links[item.link], files, existing)
			item.records = make(map[string]int, len(item.table.Records))
			for i, record := range item.table.Records {
				item.records[record.Ref] = i
			}
		}
		item.column, _ = item.table.column(reference.Field)
		if item.table.Kind == linkTargetFile {
			item.computed = results[item.table.Key+"\x00"+reference.Field]
		}
		inputs = append(inputs, item)
	}

	savedNumbers := source.loadCells().numbers[source.position(field.Name)]
	cells := make([]calculatedCell, len(source.Records))
	report.Total = len(source.Records)
	for row, record := range source.Records {
		block := func(reason, column string) {
			report.BlockedCount++
			if len(report.Blocked) < maxCalculationExamples {
				report.Blocked = append(report.Blocked, calculationBlock{Row: recordRow(record), Reason: reason, Column: column})
			}
		}
		data := map[string]interface{}{}
		blocked := false
		scale := 0.0 // the largest number that went in
		for _, item := range inputs {
			index := row
			if item.link >= 0 {
				refs := resolutions[item.link].Refs[row]
				if len(refs) != 1 {
					column, _ := source.column(item.reference.Object)
					block("unlinked", column.Label)
					blocked = true
					break
				}
				found, ok := item.records[refs[0]]
				if !ok { // a record created from its name only
					block("empty", item.table.DisplayName+"."+item.column.Label)
					blocked = true
					break
				}
				index = found
			}
			label := item.column.Label
			if item.link >= 0 {
				label = item.table.DisplayName + "." + label
			}
			var number float64
			reason := ""
			if item.computed != nil {
				if !item.computed[index].ok {
					reason = "empty"
				}
				number = item.computed[index].value
			} else if text := strings.TrimSpace(item.table.Records[index].Values[item.reference.Field]); text == "" {
				reason = "empty"
			} else if parsed, err := strconv.ParseFloat(text, 64); err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
				reason = "text"
			} else {
				number = parsed
			}
			if reason != "" {
				block(reason, label)
				blocked = true
				break
			}
			scale = math.Max(scale, math.Abs(number))
			if item.link < 0 {
				data[item.reference.Field] = number
			} else {
				object, _ := data[item.reference.Object].(map[string]interface{})
				if object == nil {
					object = map[string]interface{}{}
					data[item.reference.Object] = object
				}
				object[item.reference.Field] = number
			}
		}
		if blocked {
			continue
		}
		value, err := utils.EvaluateEquation(field.Equation, data)
		result, ok := value.(float64)
		if err != nil || !ok || math.IsNaN(result) || math.IsInf(result, 0) {
			block("zero", "")
			continue
		}
		cells[row] = calculatedCell{value: result, ok: true}
		report.Calculated++
		saved := strings.TrimSpace(record.Values[field.Name])
		if exact, ok := savedNumbers[recordRow(record)]; ok {
			saved = exact
		}
		if saved == "" {
			report.UncomparedCount++
			continue
		}
		number, err := strconv.ParseFloat(saved, 64)
		if err != nil || !sameNumber(number, result, scale) {
			report.DifferenceCount++
			if len(report.Differences) < maxCalculationExamples {
				report.Differences = append(report.Differences, calculationDifference{Row: recordRow(record), Excel: saved, Calculated: result})
			}
		}
	}
	return cells
}
