package controllers

import (
	"fmt"
	"mime/multipart"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/osmansam/autotableGo/models"
	"github.com/xuri/excelize/v2"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/text/unicode/norm"
)

const (
	maxExcelImportFiles      = 20
	maxExcelImportRows       = 50000
	maxExcelUnzipBytes       = 256 * 1024 * 1024
	maxReportedLinkProblems  = 200
	maxProblemCandidates     = 10
	maxTypoComparisonRecords = 5000

	linkTargetFile     = "file"
	linkTargetExisting = "existing"

	linkResolveEmpty  = "empty"
	linkResolveCreate = "create"
)

var importSchemaNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// importColumn describes a column that can take part in a link.
type importColumn struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Type  string `json:"type"`
}

// importRecord is one row of an uploaded file or one existing record.
type importRecord struct {
	Ref    string
	ID     primitive.ObjectID
	Values map[string]string
}

// importTable is an uploaded file or an existing collection. Existing
// collections are only ever read.
type importTable struct {
	Kind        string
	Key         string
	FileName    string
	SchemaName  string
	DisplayName string
	Columns     []importColumn
	Records     []importRecord

	positions map[int]string // Excel column (from 0) -> field name
	upload    *multipart.FileHeader
	cells     *sheetCells
}

// ImportPlan is what the user confirmed on the review screen.
type ImportPlan struct {
	Tables []ImportPlanTable `json:"tables"`
	Links  []ImportLink      `json:"links"`
	// Calculations lists only the columns that stay calculated.
	Calculations []ImportCalculation `json:"calculations"`
	// Pages is empty when no pages should be created.
	Pages []ImportPage `json:"pages"`
}

type ImportPlanTable struct {
	Key        string `json:"key"`
	SchemaName string `json:"schemaName"`
}

type ImportLinkTarget struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

type ImportTieBreaker struct {
	Column  string `json:"column"`
	MatchBy string `json:"matchBy"`
}

type ImportLink struct {
	Source     string            `json:"source"`
	Column     string            `json:"column"`
	Target     ImportLinkTarget  `json:"target"`
	MatchBy    string            `json:"matchBy"`
	ShowAs     string            `json:"showAs"`
	Multiple   bool              `json:"multiple"`
	TieBreaker *ImportTieBreaker `json:"tieBreaker,omitempty"`
	// OnMissing and OnAmbiguous are defaults; empty means "not decided yet".
	OnMissing   string `json:"onMissing"`
	OnAmbiguous string `json:"onAmbiguous"`
	// ValueChoices answers a missing value everywhere it occurs. RowChoices
	// answers a duplicate name in one row, since two rows may mean two people.
	ValueChoices map[string]string `json:"valueChoices,omitempty"`
	RowChoices   map[string]string `json:"rowChoices,omitempty"`
}

type LinkCandidate struct {
	Ref   string `json:"ref"`
	Label string `json:"label"`
}

type LinkProblem struct {
	Key        string          `json:"key"`
	Value      string          `json:"value"`
	Row        int             `json:"row,omitempty"`
	Context    string          `json:"context,omitempty"`
	Count      int             `json:"count"`
	Candidates []LinkCandidate `json:"candidates"`
}

// LinkReport counts cell values, so a comma-separated cell counts each value.
type LinkReport struct {
	Total          int           `json:"total"`
	Matched        int           `json:"matched"`
	MissingCount   int           `json:"missingCount"`
	MissingValues  int           `json:"missingValues"`
	AmbiguousCount int           `json:"ambiguousCount"`
	Unresolved     int           `json:"unresolved"`
	Missing        []LinkProblem `json:"missing"`
	Ambiguous      []LinkProblem `json:"ambiguous"`
}

type linkCreate struct {
	Key   string
	Value string
}

// linkResolution holds, per source row, the refs of the linked records.
type linkResolution struct {
	Report  LinkReport
	Refs    [][]string
	Creates []linkCreate
}

func readImportTable(key string, file *multipart.FileHeader) (*importTable, error) {
	if !strings.EqualFold(filepath.Ext(file.Filename), ".xlsx") {
		return nil, fmt.Errorf("save it as .xlsx first; other formats are not supported")
	}
	opened, err := file.Open()
	if err != nil {
		return nil, fmt.Errorf("the file could not be opened")
	}
	defer opened.Close()
	workbook, err := excelize.OpenReader(opened, excelize.Options{UnzipSizeLimit: maxExcelUnzipBytes})
	if err != nil {
		return nil, fmt.Errorf("the file is not a readable Excel workbook")
	}
	defer workbook.Close()
	sheet := workbook.GetSheetName(0)
	if sheet == "" {
		return nil, fmt.Errorf("the workbook has no sheets")
	}
	rows, err := workbook.GetRows(sheet)
	if err != nil {
		return nil, fmt.Errorf("the first sheet could not be read")
	}
	table, err := buildImportTable(key, file.Filename, rows)
	if err != nil {
		return nil, err
	}
	table.upload = file
	return table, nil
}

func buildImportTable(key, fileName string, rows [][]string) (*importTable, error) {
	displayName := strings.TrimSpace(strings.TrimSuffix(filepath.Base(fileName), filepath.Ext(fileName)))
	table := &importTable{Kind: linkTargetFile, Key: key, FileName: fileName, SchemaName: importIdentifier(displayName), DisplayName: displayName, positions: map[int]string{}}
	if len(rows) == 0 {
		return nil, fmt.Errorf("the first sheet is empty")
	}
	// Keep each header's own position: a blank header must not shift the rest.
	positions := []int{}
	used := map[string]int{}
	for position, header := range rows[0] {
		label := strings.TrimSpace(header)
		if label == "" {
			continue
		}
		name := importIdentifier(label)
		used[name]++
		for used[name] > 1 {
			next := name + strconv.Itoa(used[name])
			if used[next] == 0 {
				name = next
				used[name] = 1
				break
			}
			used[name]++
		}
		positions = append(positions, position)
		table.positions[position] = name
		table.Columns = append(table.Columns, importColumn{Name: name, Label: label})
	}
	if len(table.Columns) == 0 {
		return nil, fmt.Errorf("the first row must contain column names")
	}
	samples := make([][]string, len(table.Columns))
	for rowIndex, row := range rows[1:] {
		values := map[string]string{}
		for i, position := range positions {
			if position >= len(row) || strings.TrimSpace(row[position]) == "" {
				continue
			}
			values[table.Columns[i].Name] = row[position]
			samples[i] = append(samples[i], row[position])
		}
		if len(values) == 0 {
			continue
		}
		// Refs use the row number the user sees in Excel.
		table.Records = append(table.Records, importRecord{Ref: "row:" + strconv.Itoa(rowIndex+2), ID: primitive.NewObjectID(), Values: values})
	}
	if len(table.Records) == 0 {
		return nil, fmt.Errorf("it needs a header row and at least one data row")
	}
	if len(table.Records) > maxExcelImportRows {
		return nil, fmt.Errorf("it has more than %d rows", maxExcelImportRows)
	}
	for i := range table.Columns {
		table.Columns[i].Type = importColumnType(samples[i])
	}
	return table, nil
}

// importColumnType looks at every value. Codes such as "0012" and plain 1/0
// columns must not turn into numbers or switches that lose information.
func importColumnType(values []string) string {
	kind := detectFieldType(values)
	switch kind {
	case "int", "float", "bool":
		wordSeen := false
		for _, value := range values {
			trimmed := strings.TrimLeft(strings.TrimSpace(value), "+-")
			if len(trimmed) > 1 && trimmed[0] == '0' && trimmed[1] != '.' {
				return "string"
			}
			if strings.HasPrefix(strings.TrimSpace(value), "+") {
				return "string"
			}
			if !isNumeric(value) {
				wordSeen = true
			}
		}
		if kind == "bool" && !wordSeen {
			return "int"
		}
	case "string":
		// detectFieldType rejects a mix such as 1, 2.5; that is still a number.
		if len(values) == 0 {
			return kind
		}
		for _, value := range values {
			trimmed := strings.TrimSpace(value)
			if !isNumeric(trimmed) || strings.HasPrefix(trimmed, "+") || len(trimmed) > 1 && trimmed[0] == '0' && trimmed[1] != '.' {
				return kind
			}
		}
		return "float"
	}
	return kind
}

var identifierFold = strings.NewReplacer("ı", "i", "İ", "I", "ß", "ss", "ø", "o", "Ø", "O", "æ", "ae", "Æ", "AE", "ł", "l", "Ł", "L")

// importIdentifier keeps accented headers readable: "Müşteri Adı" -> musteriAdi.
func importIdentifier(label string) string {
	var plain strings.Builder
	for _, r := range norm.NFD.String(identifierFold.Replace(label)) {
		if !unicode.Is(unicode.Mn, r) {
			plain.WriteRune(r)
		}
	}
	name := sanitizeFieldName(plain.String())
	if name[0] >= '0' && name[0] <= '9' {
		name = "field" + name
	}
	return name
}

// linkKey is how two cells are compared: spacing, capitals and Turkish i/ı are
// ignored, and 42 equals 42.0. Leading zeros still matter.
func linkKey(value string) string {
	folded := strings.ToLower(norm.NFC.String(strings.Join(strings.Fields(value), " ")))
	folded = strings.ReplaceAll(strings.ReplaceAll(folded, "i\u0307", "i"), "ı", "i")
	if strings.Contains(folded, ".") && isNumeric(folded) && !strings.ContainsAny(folded, "exn") {
		folded = strings.TrimSuffix(strings.TrimRight(folded, "0"), ".")
	}
	return folded
}

func (table *importTable) column(name string) (importColumn, bool) {
	for _, column := range table.Columns {
		if column.Name == name {
			return column, true
		}
	}
	return importColumn{}, false
}

func (table *importTable) index(column string) map[string][]int {
	index := map[string][]int{}
	for i, record := range table.Records {
		if key := linkKey(record.Values[column]); key != "" {
			index[key] = append(index[key], i)
		}
	}
	return index
}

func (table *importTable) describe(record importRecord, first string) string {
	parts := []string{}
	if value := strings.TrimSpace(record.Values[first]); value != "" {
		parts = append(parts, value)
	}
	for _, column := range table.Columns {
		if len(parts) == 4 {
			break
		}
		if value := strings.TrimSpace(record.Values[column.Name]); value != "" && column.Name != first {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, " · ")
}

func splitLinkedValues(value string, multiple bool) []string {
	if !multiple {
		if strings.TrimSpace(value) == "" {
			return nil
		}
		return []string{strings.TrimSpace(value)}
	}
	var parts []string
	seen := map[string]bool{}
	for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		if key := linkKey(part); key != "" && !seen[key] {
			seen[key] = true
			parts = append(parts, strings.TrimSpace(part))
		}
	}
	return parts
}

// resolveLink finds the linked record for every row. It never guesses: missing
// and duplicate values stay unresolved until the user decides.
func resolveLink(link ImportLink, source, target *importTable) (linkResolution, error) {
	resolution := linkResolution{Refs: make([][]string, len(source.Records)), Report: LinkReport{Missing: []LinkProblem{}, Ambiguous: []LinkProblem{}}}
	report := &resolution.Report
	index := target.index(link.MatchBy)
	refs := make(map[string]bool, len(target.Records))
	for _, record := range target.Records {
		refs[record.Ref] = true
	}
	missing := map[string]*LinkProblem{}
	missingOrder := []string{}

	for rowIndex, row := range source.Records {
		for _, value := range splitLinkedValues(row.Values[link.Column], link.Multiple) {
			report.Total++
			key := linkKey(value)
			matches := index[key]
			if len(matches) > 1 {
				matches = narrowMatches(matches, value, link, row, target)
			}
			if len(matches) == 1 {
				report.Matched++
				resolution.Refs[rowIndex] = append(resolution.Refs[rowIndex], target.Records[matches[0]].Ref)
				continue
			}

			choice := ""
			if len(matches) == 0 {
				report.MissingCount++
				problem := missing[key]
				if problem == nil {
					problem = &LinkProblem{Key: key, Value: value}
					missing[key] = problem
					missingOrder = append(missingOrder, key)
				}
				problem.Count++
				choice = firstNonEmpty(link.ValueChoices[key], link.OnMissing)
			} else {
				report.AmbiguousCount++
				problemKey := row.Ref + "|" + key
				if len(report.Ambiguous) < maxReportedLinkProblems {
					problem := LinkProblem{Key: problemKey, Value: value, Count: 1, Context: source.describe(row, link.Column)}
					problem.Row, _ = strconv.Atoi(strings.TrimPrefix(row.Ref, "row:"))
					for _, match := range matches {
						if len(problem.Candidates) == maxProblemCandidates {
							break
						}
						record := target.Records[match]
						problem.Candidates = append(problem.Candidates, LinkCandidate{Ref: record.Ref, Label: target.describe(record, link.ShowAs)})
					}
					report.Ambiguous = append(report.Ambiguous, problem)
				}
				choice = firstNonEmpty(link.RowChoices[problemKey], link.OnAmbiguous)
				if choice == linkResolveCreate {
					return resolution, fmt.Errorf("choose one of the matching records for %q", value)
				}
			}

			switch {
			case choice == "":
				report.Unresolved++
			case choice == linkResolveEmpty:
			case choice == linkResolveCreate:
				if target.Kind != linkTargetFile {
					return resolution, fmt.Errorf("new records cannot be added to the existing collection %q during an import", target.SchemaName)
				}
				resolution.Refs[rowIndex] = append(resolution.Refs[rowIndex], "new:"+key)
				if missing[key].Count == 1 {
					resolution.Creates = append(resolution.Creates, linkCreate{Key: key, Value: value})
				}
			case refs[choice]:
				resolution.Refs[rowIndex] = append(resolution.Refs[rowIndex], choice)
			default:
				return resolution, fmt.Errorf("the record chosen for %q no longer exists", value)
			}
		}
	}

	report.MissingValues = len(missingOrder)
	sort.SliceStable(missingOrder, func(a, b int) bool { return missing[missingOrder[a]].Count > missing[missingOrder[b]].Count })
	for _, key := range missingOrder {
		if len(report.Missing) == maxReportedLinkProblems {
			break
		}
		problem := missing[key]
		problem.Candidates = closestRecords(key, link, target)
		report.Missing = append(report.Missing, *problem)
	}
	return resolution, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// narrowMatches prefers an exact spelling, then the optional second column.
func narrowMatches(matches []int, value string, link ImportLink, row importRecord, target *importTable) []int {
	keep := func(accept func(importRecord) bool) []int {
		var kept []int
		for _, match := range matches {
			if accept(target.Records[match]) {
				kept = append(kept, match)
			}
		}
		return kept
	}
	if exact := keep(func(r importRecord) bool { return strings.TrimSpace(r.Values[link.MatchBy]) == value }); len(exact) == 1 {
		return exact
	}
	if link.TieBreaker != nil {
		wanted := linkKey(row.Values[link.TieBreaker.Column])
		if wanted != "" {
			if narrowed := keep(func(r importRecord) bool { return linkKey(r.Values[link.TieBreaker.MatchBy]) == wanted }); len(narrowed) > 0 {
				return narrowed
			}
		}
	}
	return matches
}

func closestRecords(key string, link ImportLink, target *importTable) []LinkCandidate {
	candidates := []LinkCandidate{}
	length := len([]rune(key))
	if length < 4 || isNumeric(key) || len(target.Records) > maxTypoComparisonRecords {
		return candidates
	}
	limit := 1
	if length >= 8 {
		limit = 2
	}
	type scored struct{ record, distance int }
	var found []scored
	for i, record := range target.Records {
		if other := linkKey(record.Values[link.MatchBy]); other != "" {
			if distance := editDistance(key, other, limit); distance <= limit {
				found = append(found, scored{i, distance})
			}
		}
	}
	sort.SliceStable(found, func(a, b int) bool { return found[a].distance < found[b].distance })
	for _, match := range found {
		if len(candidates) == 3 {
			break
		}
		record := target.Records[match.record]
		candidates = append(candidates, LinkCandidate{Ref: record.Ref, Label: target.describe(record, link.ShowAs)})
	}
	return candidates
}

func editDistance(a, b string, limit int) int {
	left, right := []rune(a), []rune(b)
	if len(left)-len(right) > limit || len(right)-len(left) > limit {
		return limit + 1
	}
	previous := make([]int, len(right)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := range left {
		current := make([]int, len(right)+1)
		current[0] = i + 1
		for j := range right {
			cost := 1
			if left[i] == right[j] {
				cost = 0
			}
			current[j+1] = min(previous[j]+cost, previous[j+1]+1, current[j]+1)
		}
		previous = current
	}
	return previous[len(right)]
}

type linkProfile struct {
	keys   map[string]int
	filled int
}

func profileColumn(table *importTable, column string) linkProfile {
	profile := linkProfile{keys: map[string]int{}}
	for _, record := range table.Records {
		if key := linkKey(record.Values[column]); key != "" {
			profile.keys[key]++
			profile.filled++
		}
	}
	return profile
}

func linkableType(kind string) bool {
	return kind == "string" || kind == "int" || kind == "uuid" || kind == "autoIncrementId"
}

// keyColumn accepts customer_id, "Product Code" or siparisNo, not a bare "ID".
func keyColumn(name string) bool {
	for _, suffix := range []string{"Id", "Code", "No", "Kodu", "Kod", "Sku"} {
		if len(name) > len(suffix) && strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

type scoredLink struct {
	link       ImportLink
	score      float64
	named      bool
	identity   bool // the source column names its own record, like Customers.Name
	duplicates bool
}

// suggestLinks compares cell values, using names only as extra evidence. Whole
// numbers need a matching name because 1, 2, 3 overlap in almost any table.
func suggestLinks(files, existing []*importTable) []ImportLink {
	targets := append(append([]*importTable{}, files...), existing...)
	profiles := map[string]linkProfile{}
	profile := func(table *importTable, column string) linkProfile {
		key := table.Kind + "\x00" + table.Key + "\x00" + column
		if _, ok := profiles[key]; !ok {
			profiles[key] = profileColumn(table, column)
		}
		return profiles[key]
	}

	var best []scoredLink
	for _, source := range files {
		perTarget := map[string][]scoredLink{}
		for _, column := range source.Columns {
			if !linkableType(column.Type) {
				continue
			}
			sourceProfile := profile(source, column.Name)
			var winner *scoredLink
			for _, target := range targets {
				if target == source {
					continue
				}
				namesTable := headerNamesTable(column.Label, target)
				for position, match := range target.Columns {
					// "customer_id" in both files is evidence too, as long as
					// it leads the other file and is not just "id".
					sameKey := match.Name == column.Name && keyColumn(column.Name)
					named := namesTable || sameKey && position == 0
					if !linkableType(match.Type) {
						continue
					}
					targetProfile := profile(target, match.Name)
					if targetProfile.filled == 0 || float64(len(targetProfile.keys))/float64(targetProfile.filled) < 0.9 {
						continue
					}
					shared := 0
					for key := range sourceProfile.keys {
						if targetProfile.keys[key] > 0 {
							shared++
						}
					}
					if shared == 0 {
						continue
					}
					coverage := float64(shared) / float64(len(sourceProfile.keys))
					numeric := column.Type == "int" || match.Type == "int"
					// Real files contain typos and missing people, so text that
					// overlaps by half is worth suggesting; the user confirms it.
					strong := shared >= 2 && coverage >= 0.8 || shared >= 3 && coverage >= 0.5
					if named && coverage < 0.3 || !named && (numeric || !strong) {
						continue
					}
					score := coverage
					if namesTable {
						score++
					}
					if sameKey {
						score += 0.5
					}
					if winner == nil || score > winner.score {
						winner = &scoredLink{score: score, named: named, identity: displayColumn(source, "") == column.Name || headerNamesTable(column.Label, source), duplicates: len(targetProfile.keys) < targetProfile.filled, link: ImportLink{
							Source: source.Key, Column: column.Name, Target: ImportLinkTarget{Kind: target.Kind, Key: target.Key},
							MatchBy: match.Name, ShowAs: displayColumn(target, match.Name),
						}}
					}
				}
			}
			if winner != nil {
				key := winner.link.Target.Kind + "\x00" + winner.link.Target.Key
				perTarget[key] = append(perTarget[key], *winner)
			}
		}
		for _, target := range targets {
			best = append(best, mergeSameTarget(perTarget[target.Kind+"\x00"+target.Key])...)
		}
	}

	links := []ImportLink{}
	for i, candidate := range best {
		if !losesToReverse(i, candidate, best, files) {
			links = append(links, candidate.link)
		}
	}
	return breakCycles(links)
}

// mergeSameTarget keeps "Sold by" and "Approved by" (both match on Code) but
// folds "Customer name" + "Customer phone" into one link, because those two
// columns describe the same customer. The second becomes the tie-breaker.
func mergeSameTarget(candidates []scoredLink) []scoredLink {
	if len(candidates) < 2 {
		return candidates
	}
	winner := candidates[0]
	for _, candidate := range candidates[1:] {
		if candidate.score > winner.score || candidate.score == winner.score && winner.duplicates && !candidate.duplicates {
			winner = candidate
		}
	}
	var kept []scoredLink
	var other *scoredLink
	for i, candidate := range candidates {
		if candidate.link.MatchBy == winner.link.MatchBy {
			kept = append(kept, candidate)
		} else if other == nil {
			other = &candidates[i]
		}
	}
	if other != nil && winner.duplicates && len(kept) == 1 {
		kept[0].link.TieBreaker = &ImportTieBreaker{Column: other.link.Column, MatchBy: other.link.MatchBy}
	}
	return kept
}

// losesToReverse drops the weaker of "Orders -> Customers" and "Customers ->
// Orders" when the same pair of files matched in both directions.
func losesToReverse(index int, candidate scoredLink, all []scoredLink, files []*importTable) bool {
	if candidate.link.Target.Kind != linkTargetFile {
		return false
	}
	rows := map[string]int{}
	for _, file := range files {
		rows[file.Key] = len(file.Records)
	}
	for i, other := range all {
		if i == index || other.link.Target.Kind != linkTargetFile || other.link.Source != candidate.link.Target.Key || other.link.Target.Key != candidate.link.Source {
			continue
		}
		if other.named != candidate.named {
			if other.named {
				return true
			}
			continue
		}
		if other.identity != candidate.identity {
			if candidate.identity {
				return true
			}
			continue
		}
		sourceRows, otherRows := rows[candidate.link.Source], rows[other.link.Source]
		if sourceRows != otherRows {
			if otherRows > sourceRows {
				return true
			}
			continue
		}
		if other.score > candidate.score || other.score == candidate.score && i < index {
			return true
		}
	}
	return false
}

func breakCycles(links []ImportLink) []ImportLink {
	kept := []ImportLink{}
	for _, link := range links {
		if _, err := orderLinkedTables(nil, append(append([]ImportLink{}, kept...), link)); err == nil {
			kept = append(kept, link)
		}
	}
	return kept
}

// orderLinkedTables returns keys with linked-to files first.
func orderLinkedTables(tables []*importTable, links []ImportLink) ([]string, error) {
	needs := map[string][]string{}
	for _, link := range links {
		if link.Target.Kind == linkTargetFile && link.Target.Key != link.Source {
			needs[link.Source] = append(needs[link.Source], link.Target.Key)
		}
	}
	keys := []string{}
	for _, table := range tables {
		keys = append(keys, table.Key)
	}
	if tables == nil {
		for key := range needs {
			keys = append(keys, key)
		}
	}
	state := map[string]int{}
	order := []string{}
	var visit func(string) error
	visit = func(key string) error {
		if state[key] == 1 {
			return fmt.Errorf("files cannot link to each other in a circle; remove one of those links")
		}
		if state[key] == 2 {
			return nil
		}
		state[key] = 1
		for _, next := range needs[key] {
			if err := visit(next); err != nil {
				return err
			}
		}
		state[key] = 2
		order = append(order, key)
		return nil
	}
	for _, key := range keys {
		if err := visit(key); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func compactName(value string) string {
	return strings.ToLower(importIdentifier(value))
}

// headerNamesTable accepts "Customer", "customerId", "Müşteri" for a table
// called Customers / Müşteriler.
func headerNamesTable(header string, table *importTable) bool {
	compact := compactName(header)
	for _, name := range []string{table.SchemaName, table.DisplayName} {
		stem := compactName(name)
		for _, form := range []string{stem, strings.TrimSuffix(stem, "s"), strings.TrimSuffix(stem, "es"), strings.TrimSuffix(strings.TrimSuffix(stem, "lar"), "ler")} {
			if len(form) >= 3 && strings.Contains(compact, form) {
				return true
			}
		}
		if singular, ok := strings.CutSuffix(stem, "ies"); ok && len(singular) >= 2 && strings.Contains(compact, singular+"y") {
			return true
		}
	}
	return false
}

var displayNames = []string{"name", "fullname", "title", "label", "ad", "adi", "adsoyad", "isim", "unvan", "baslik"}

// displayColumn prefers a readable name over the code or email matched on.
func displayColumn(table *importTable, matchBy string) string {
	for _, wanted := range displayNames {
		for _, column := range table.Columns {
			if strings.EqualFold(column.Name, wanted) {
				return column.Name
			}
		}
	}
	for _, column := range table.Columns {
		name := strings.ToLower(column.Name)
		if column.Type == "string" && (strings.HasSuffix(name, "name") || strings.HasSuffix(name, "adi") || strings.HasSuffix(name, "title")) {
			return column.Name
		}
	}
	return matchBy
}

func applyPlanTables(plan ImportPlan, files []*importTable) error {
	names := map[string]string{}
	for _, table := range plan.Tables {
		names[table.Key] = strings.TrimSpace(table.SchemaName)
	}
	seen := map[string]bool{}
	for _, file := range files {
		if name := names[file.Key]; name != "" {
			file.SchemaName = name
		}
		if !importSchemaNamePattern.MatchString(file.SchemaName) {
			return fmt.Errorf("%q is not a valid collection name; use letters, numbers and underscores, starting with a letter", file.SchemaName)
		}
		if lower := strings.ToLower(file.SchemaName); seen[lower] {
			return fmt.Errorf("two files use the collection name %q", file.SchemaName)
		} else {
			seen[lower] = true
		}
		for _, restricted := range models.RestrictedSchemaNames {
			if strings.EqualFold(restricted, file.SchemaName) {
				return fmt.Errorf("the collection name %q is reserved", file.SchemaName)
			}
		}
	}
	return nil
}

func validateLinks(links []ImportLink, files, existing []*importTable) error {
	linked := map[string]bool{}
	for _, link := range links {
		source := findImportTable(files, link.Source)
		if source == nil {
			return fmt.Errorf("a link refers to a file that was not uploaded")
		}
		target := linkTargetTable(link, files, existing)
		if target == nil {
			return fmt.Errorf("a link from %q refers to a collection that is not available", source.DisplayName)
		}
		column, ok := source.column(link.Column)
		if !ok {
			return fmt.Errorf("%q has no column %q", source.DisplayName, link.Column)
		}
		if linked[link.Source+"\x00"+link.Column] {
			return fmt.Errorf("the column %q is linked twice", column.Label)
		}
		linked[link.Source+"\x00"+link.Column] = true
		for _, name := range []string{link.MatchBy, link.ShowAs} {
			if _, ok := target.column(name); !ok {
				return fmt.Errorf("%q has no column %q", target.DisplayName, name)
			}
		}
		if link.TieBreaker != nil {
			_, sourceOK := source.column(link.TieBreaker.Column)
			_, targetOK := target.column(link.TieBreaker.MatchBy)
			if !sourceOK || !targetOK {
				return fmt.Errorf("the second matching column for %q does not exist", column.Label)
			}
		}
	}
	// Show as must stay readable text, not another link's record ID.
	for _, link := range links {
		if link.Target.Kind == linkTargetFile && linked[link.Target.Key+"\x00"+link.ShowAs] {
			return fmt.Errorf("%q cannot be shown because it is itself a link; choose another Show as column", link.ShowAs)
		}
	}
	_, err := orderLinkedTables(files, links)
	return err
}

func findImportTable(tables []*importTable, key string) *importTable {
	for _, table := range tables {
		if table.Key == key {
			return table
		}
	}
	return nil
}

func linkTargetTable(link ImportLink, files, existing []*importTable) *importTable {
	switch link.Target.Kind {
	case linkTargetFile:
		return findImportTable(files, link.Target.Key)
	case linkTargetExisting:
		return findImportTable(existing, link.Target.Key)
	}
	return nil
}
