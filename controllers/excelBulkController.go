package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/utils"
	"github.com/osmansam/autotableGo/ws"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const (
	excelImportTimeout      = 2 * time.Minute
	excelImportInsertBatch  = 1000
	maxExistingLinkRecords  = 50000
	maxExistingScanRecords  = 20000
	maxExistingScanSchemas  = 50
	excelImportGenericError = "The import could not be completed. Nothing was saved."
)

type analyzedTable struct {
	Key         string         `json:"key"`
	FileName    string         `json:"fileName"`
	SchemaName  string         `json:"schemaName"`
	DisplayName string         `json:"displayName"`
	RowCount    int            `json:"rowCount"`
	NameTaken   bool           `json:"nameTaken"`
	Columns     []importColumn `json:"columns"`
}

type analyzedCollection struct {
	SchemaName string         `json:"schemaName"`
	Columns    []importColumn `json:"columns"`
}

func excelImportFailure(c *fiber.Ctx, err error) error {
	status, message := fiber.StatusInternalServerError, excelImportGenericError
	var known *fiber.Error
	if errors.As(err, &known) {
		status, message = known.Code, known.Message
	} else {
		log.Printf("Excel import failed: %v", err)
	}
	return c.Status(status).JSON(responses.GeneralResponse{Status: status, Message: message})
}

func badImport(format string, args ...interface{}) error {
	return fiber.NewError(fiber.StatusBadRequest, fmt.Sprintf(format, args...))
}

// AnalyzeExcelImport reads the files, suggests links (or checks the links sent
// back in "plan") and saves nothing.
func AnalyzeExcelImport(c *fiber.Ctx) error {
	tenantID, projectID, err := utils.GetTenantAndProjectContext(c)
	if err != nil {
		return excelImportFailure(c, badImport("Invalid tenant or project"))
	}
	files, plan, err := readExcelImportRequest(c)
	if err != nil {
		return excelImportFailure(c, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), excelImportTimeout)
	defer cancel()

	containers, err := loadImportContainers(ctx, tenantID, projectID)
	if err != nil {
		return excelImportFailure(c, err)
	}
	existing := linkableCollections(containers)

	var links []ImportLink
	suggestions := []suggestedCalculation{}
	calculations := []ImportCalculation{}
	if plan != nil {
		links, calculations = plan.Links, plan.Calculations
		if err := loadLinkedRecords(ctx, tenantID, projectID, existing, links); err != nil {
			return excelImportFailure(c, err)
		}
	} else {
		if err := loadRecordsForSuggestions(ctx, tenantID, projectID, existing); err != nil {
			return excelImportFailure(c, err)
		}
		suggestions, links = suggestCalculations(files, suggestLinks(files, existing))
		for _, suggestion := range suggestions {
			if suggestion.Equation != "" {
				calculations = append(calculations, suggestion.ImportCalculation)
			}
		}
	}
	if err := validateLinks(links, files, existing); err != nil {
		return excelImportFailure(c, badImport("%s", err.Error()))
	}
	reports := make([]LinkReport, 0, len(links))
	resolutions := make([]linkResolution, 0, len(links))
	for _, link := range links {
		resolution, err := resolveLink(link, findImportTable(files, link.Source), linkTargetTable(link, files, existing))
		if err != nil {
			return excelImportFailure(c, badImport("%s", err.Error()))
		}
		reports = append(reports, resolution.Report)
		resolutions = append(resolutions, resolution)
	}
	check := calculateImport
	if plan == nil {
		check = suggestCalculationReports
	}
	_, calculationReports, err := check(calculations, files, existing, links, resolutions)
	if err != nil {
		return excelImportFailure(c, badImport("%s", err.Error()))
	}

	taken := takenSchemaNames(containers)
	tables := make([]analyzedTable, 0, len(files))
	for _, file := range files {
		tables = append(tables, analyzedTable{Key: file.Key, FileName: file.FileName, SchemaName: file.SchemaName, DisplayName: file.DisplayName,
			RowCount: len(file.Records), NameTaken: taken[strings.ToLower(file.SchemaName)], Columns: file.Columns})
	}
	collections := make([]analyzedCollection, 0, len(existing))
	for _, table := range existing {
		collections = append(collections, analyzedCollection{SchemaName: table.SchemaName, Columns: table.Columns})
	}
	if links == nil {
		links = []ImportLink{}
	}
	if calculations == nil {
		calculations = []ImportCalculation{}
	}
	return c.JSON(responses.GeneralResponse{Status: fiber.StatusOK, Message: "Excel files analyzed", Data: map[string]interface{}{
		"tables": tables, "existing": collections, "links": links, "reports": reports,
		"suggestedCalculations": suggestions, "calculations": calculations, "calculationReports": calculationReports,
	}})
}

// UploadMultipleExcel creates one collection per file using the confirmed plan.
// It only adds new collections and never edits records in existing ones.
func UploadMultipleExcel(c *fiber.Ctx) error {
	tenantID, projectID, err := utils.GetTenantAndProjectContext(c)
	if err != nil {
		return excelImportFailure(c, badImport("Invalid tenant or project"))
	}
	files, plan, err := readExcelImportRequest(c)
	if err != nil {
		return excelImportFailure(c, err)
	}
	if plan == nil {
		return excelImportFailure(c, badImport("Review the links between your files before importing"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), excelImportTimeout)
	defer cancel()

	results, pages, err := importLinkedTables(ctx, tenantID, projectID, files, *plan)
	if err != nil {
		return excelImportFailure(c, err)
	}
	userID, _ := c.Locals("userID").(string)
	ws.EmitContainerChanged(userID, tenantID, projectID)
	if len(pages) > 0 {
		ws.EmitPageChanged(userID, tenantID, projectID)
	}
	return c.Status(fiber.StatusCreated).JSON(responses.GeneralResponse{Status: fiber.StatusCreated, Message: "Excel files imported", Data: map[string]interface{}{
		"collections": results, "pages": pages,
	}})
}

func readExcelImportRequest(c *fiber.Ctx) ([]*importTable, *ImportPlan, error) {
	form, err := c.MultipartForm()
	if err != nil {
		return nil, nil, badImport("Failed to parse form data")
	}
	uploads := form.File["files"]
	if len(uploads) == 0 {
		return nil, nil, badImport("At least one Excel file is required")
	}
	if len(uploads) > maxExcelImportFiles {
		return nil, nil, badImport("Upload at most %d files at a time", maxExcelImportFiles)
	}
	files := make([]*importTable, 0, len(uploads))
	rows := 0
	for i, upload := range uploads {
		table, err := readImportTable(strconv.Itoa(i), upload)
		if err != nil {
			return nil, nil, badImport("%s: %s", upload.Filename, err.Error())
		}
		if rows += len(table.Records); rows > maxExcelImportRows {
			return nil, nil, badImport("These files have more than %d rows in total; import them in smaller groups", maxExcelImportRows)
		}
		files = append(files, table)
	}
	raw := form.Value["plan"]
	if len(raw) == 0 || strings.TrimSpace(raw[0]) == "" {
		return files, nil, nil
	}
	var plan ImportPlan
	if err := json.Unmarshal([]byte(raw[0]), &plan); err != nil {
		return nil, nil, badImport("The import plan is not valid")
	}
	return files, &plan, nil
}

func loadImportContainers(ctx context.Context, tenantID, projectID string) ([]models.ContainerModel, error) {
	cursor, err := utils.GetContainerCollectionForProject(tenantID, projectID).Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	var containers []models.ContainerModel
	err = cursor.All(ctx, &containers)
	return containers, err
}

func takenSchemaNames(containers []models.ContainerModel) map[string]bool {
	taken := map[string]bool{}
	for _, container := range containers {
		taken[strings.ToLower(container.SchemaName)] = true
	}
	return taken
}

// linkableCollections leaves out sign-in data and any restricted field, since
// matching shows stored values on the review screen.
func linkableCollections(containers []models.ContainerModel) []*importTable {
	var tables []*importTable
	for _, container := range containers {
		if container.IsAuthContainer || container.SchemaName == "auth" {
			continue
		}
		table := &importTable{Kind: linkTargetExisting, Key: container.SchemaName, SchemaName: container.SchemaName, DisplayName: container.SchemaName}
		for _, field := range container.Fields {
			if !linkableType(field.Type) && field.Type != "float" || field.IsHashed || field.IsLoginCredential || field.IsAuthorized || len(field.AuthorizeRole) > 0 || field.Equation != "" || field.ObjectSchemaName != "" {
				continue
			}
			label := field.Name
			if field.Frontend != nil && field.Frontend.DisplayName != "" {
				label = field.Frontend.DisplayName
			}
			table.Columns = append(table.Columns, importColumn{Name: field.Name, Label: label, Type: field.Type})
		}
		if len(table.Columns) > 0 {
			tables = append(tables, table)
		}
	}
	return tables
}

func loadExistingRecords(ctx context.Context, tenantID, projectID string, table *importTable, limit int64) (bool, error) {
	projection := bson.M{"_id": 1}
	for _, column := range table.Columns {
		projection[column.Name] = 1
	}
	cursor, err := utils.GetDynamicCollectionForProject(tenantID, projectID, table.SchemaName).Find(ctx, bson.M{}, options.Find().SetProjection(projection).SetLimit(limit+1))
	if err != nil {
		return false, err
	}
	defer cursor.Close(ctx)
	var records []importRecord
	for cursor.Next(ctx) {
		if int64(len(records)) == limit {
			return false, nil
		}
		var document bson.M
		if err := cursor.Decode(&document); err != nil {
			return false, err
		}
		id, ok := document["_id"].(primitive.ObjectID)
		if !ok {
			continue
		}
		values := map[string]string{}
		for _, column := range table.Columns {
			if value := storedText(document[column.Name]); value != "" {
				values[column.Name] = value
			}
		}
		records = append(records, importRecord{Ref: "id:" + id.Hex(), ID: id, Values: values})
	}
	if err := cursor.Err(); err != nil {
		return false, err
	}
	table.Records = records
	return true, nil
}

func storedText(value interface{}) string {
	switch typed := value.(type) {
	case string:
		return typed
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	}
	return ""
}

func loadRecordsForSuggestions(ctx context.Context, tenantID, projectID string, existing []*importTable) error {
	for i, table := range existing {
		if i == maxExistingScanSchemas {
			break
		}
		// Larger collections can still be linked by hand.
		if _, err := loadExistingRecords(ctx, tenantID, projectID, table, maxExistingScanRecords); err != nil {
			return err
		}
	}
	return nil
}

func loadLinkedRecords(ctx context.Context, tenantID, projectID string, existing []*importTable, links []ImportLink) error {
	loaded := map[string]bool{}
	for _, link := range links {
		if link.Target.Kind != linkTargetExisting || loaded[link.Target.Key] {
			continue
		}
		table := findImportTable(existing, link.Target.Key)
		if table == nil {
			continue // validateLinks reports it
		}
		complete, err := loadExistingRecords(ctx, tenantID, projectID, table, maxExistingLinkRecords)
		if err != nil {
			return err
		}
		if !complete {
			return badImport("%q has more than %d records, which is too many to link during an import", table.SchemaName, maxExistingLinkRecords)
		}
		loaded[link.Target.Key] = true
	}
	return nil
}

type linkedImport struct {
	table     *importTable
	fields    []models.Field
	documents []interface{}
	added     int
	leftEmpty int
}

// buildLinkedImport turns the plan into fields and documents without writing.
func buildLinkedImport(plan ImportPlan, files, existing []*importTable, tenantID, projectID string, now time.Time) ([]*linkedImport, error) {
	if err := applyPlanTables(plan, files); err != nil {
		return nil, badImport("%s", err.Error())
	}
	if err := validateLinks(plan.Links, files, existing); err != nil {
		return nil, badImport("%s", err.Error())
	}
	order, err := orderLinkedTables(files, plan.Links)
	if err != nil {
		return nil, badImport("%s", err.Error())
	}

	resolutions := make([]linkResolution, 0, len(plan.Links))
	for _, link := range plan.Links {
		source := findImportTable(files, link.Source)
		resolution, err := resolveLink(link, source, linkTargetTable(link, files, existing))
		if err != nil {
			return nil, badImport("%s", err.Error())
		}
		if resolution.Report.Unresolved > 0 {
			column, _ := source.column(link.Column)
			return nil, badImport("%d values in %q still need a decision", resolution.Report.Unresolved, column.Label)
		}
		resolutions = append(resolutions, resolution)
	}
	calculated, reports, err := calculateImport(plan.Calculations, files, existing, plan.Links, resolutions)
	if err != nil {
		return nil, badImport("%s", err.Error())
	}
	equations := map[string]string{}
	for i, calculation := range plan.Calculations {
		if reports[i].Error != "" {
			return nil, badImport("The calculation for %q cannot be used: %s", calculation.Column, reports[i].Error)
		}
		equations[calculation.Source+"\x00"+calculation.Column] = strings.TrimSpace(calculation.Equation)
	}

	imports := map[string]*linkedImport{}
	documents := map[string][]bson.M{}
	for _, file := range files {
		item := &linkedImport{table: file}
		for _, column := range file.Columns {
			field := models.Field{Name: column.Name, Type: column.Type, IsSearchable: true,
				Frontend: &models.Frontend{DisplayName: column.Label, InvalidateKeys: []string{}}}
			if equation := equations[file.Key+"\x00"+column.Name]; equation != "" {
				field.Type, field.Equation = "float", equation
			}
			item.fields = append(item.fields, field)
		}
		for row, record := range file.Records {
			document := bson.M{"_id": record.ID, "tenantID": tenantID, "projectID": projectID, "createdAt": now, "updatedAt": now}
			for _, column := range file.Columns {
				if cells, ok := calculated[file.Key+"\x00"+column.Name]; ok {
					// Rows that cannot be calculated keep Excel's number.
					if cells[row].ok {
						document[column.Name] = cells[row].value
					} else if number, err := strconv.ParseFloat(record.Values[column.Name], 64); err == nil {
						document[column.Name] = number
					}
					continue
				}
				if value, ok := record.Values[column.Name]; ok {
					document[column.Name] = convertValue(value, column.Type)
				}
			}
			documents[file.Key] = append(documents[file.Key], document)
		}
		imports[file.Key] = item
	}

	created := map[string]primitive.ObjectID{}
	for i, link := range plan.Links {
		source, target := findImportTable(files, link.Source), linkTargetTable(link, files, existing)
		column, _ := source.column(link.Column)
		resolution := resolutions[i]

		ids := make(map[string]primitive.ObjectID, len(target.Records))
		for _, record := range target.Records {
			ids[record.Ref] = record.ID
		}
		for _, create := range resolution.Creates {
			// Two links to the same column share one new record.
			key := target.Key + "\x00" + link.MatchBy + "\x00" + create.Key
			if _, ok := created[key]; !ok {
				id := primitive.NewObjectID()
				created[key] = id
				matchBy, _ := target.column(link.MatchBy)
				documents[target.Key] = append(documents[target.Key], bson.M{"_id": id, "tenantID": tenantID, "projectID": projectID,
					"createdAt": now, "updatedAt": now, link.MatchBy: convertValue(create.Value, matchBy.Type)})
				imports[target.Key].added++
			}
			ids["new:"+create.Key] = created[key]
		}

		item := imports[source.Key]
		linked := 0
		for row, refs := range resolution.Refs {
			document := documents[source.Key][row]
			delete(document, link.Column)
			values := make([]primitive.ObjectID, 0, len(refs))
			for _, ref := range refs {
				values = append(values, ids[ref])
			}
			linked += len(values)
			if link.Multiple {
				document[link.Column] = values
			} else if len(values) > 0 {
				document[link.Column] = values[0]
			}
		}
		item.leftEmpty += resolution.Report.Total - linked

		for i := range item.fields {
			if item.fields[i].Name != link.Column {
				continue
			}
			item.fields[i].Type = "objectId"
			if link.Multiple {
				item.fields[i].Type = "objectIdArray"
			}
			item.fields[i].ObjectSchemaName = target.SchemaName
			item.fields[i].PopulationSettings = &models.PopulationSettings{FieldName: target.SchemaName, PopulatedFields: []string{link.ShowAs},
				DisplayFields: []string{link.ShowAs}, InputSelectionField: link.ShowAs, DisplayLabel: column.Label}
		}
	}

	ordered := make([]*linkedImport, 0, len(order))
	for _, key := range order {
		for _, document := range documents[key] {
			imports[key].documents = append(imports[key].documents, document)
		}
		ordered = append(ordered, imports[key])
	}
	return ordered, nil
}

func importLinkedTables(ctx context.Context, tenantID, projectID string, files []*importTable, plan ImportPlan) (results, createdPages []fiber.Map, err error) {
	containers, err := loadImportContainers(ctx, tenantID, projectID)
	if err != nil {
		return nil, nil, err
	}
	existing := linkableCollections(containers)
	if err := loadLinkedRecords(ctx, tenantID, projectID, existing, plan.Links); err != nil {
		return nil, nil, err
	}
	imports, err := buildLinkedImport(plan, files, existing, tenantID, projectID, time.Now())
	if err != nil {
		return nil, nil, err
	}

	existingPages, err := loadProjectPages(ctx, tenantID, projectID)
	if err != nil {
		return nil, nil, err
	}
	pages, err := buildImportedPages(plan.Pages, files, existingPages)
	if err != nil {
		return nil, nil, badImport("%s", err.Error())
	}

	taken := takenSchemaNames(containers)
	for _, item := range imports {
		name := item.table.SchemaName
		if taken[strings.ToLower(name)] {
			return nil, nil, badImport("A collection called %q already exists; choose another name", name)
		}
		// Leftover data without a schema must not mix with the new rows.
		count, err := utils.GetDynamicCollectionForProject(tenantID, projectID, name).CountDocuments(ctx, bson.M{}, options.Count().SetLimit(1))
		if err != nil {
			return nil, nil, err
		}
		if count > 0 {
			return nil, nil, badImport("The name %q already holds data; choose another name", name)
		}
	}

	var containerIDs []primitive.ObjectID
	defer func() {
		if err != nil {
			undoLinkedImport(tenantID, projectID, imports, containerIDs, pages)
		}
	}()
	// Rows first, schemas last: a collection appears only once it is complete.
	for _, item := range imports {
		collection := utils.GetDynamicCollectionForProject(tenantID, projectID, item.table.SchemaName)
		for start := 0; start < len(item.documents); start += excelImportInsertBatch {
			end := min(start+excelImportInsertBatch, len(item.documents))
			if _, err = collection.InsertMany(ctx, item.documents[start:end]); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, item := range imports {
		var inserted *mongo.InsertOneResult
		inserted, err = createContainerForProject(ctx, models.ContainerModel{SchemaName: item.table.SchemaName, Fields: item.fields, Routes: importedRoutes(),
			Pipelines: []models.PipelineStage{}, DynamicFunctions: []models.DynamicFunction{}, DynamicApis: []models.DynamicApiModel{},
			PopulatedRoutes: []string{}, Indexes: []models.Index{}}, tenantID, projectID)
		containerID := ""
		if inserted != nil {
			if id, ok := inserted.InsertedID.(primitive.ObjectID); ok {
				containerIDs = append(containerIDs, id)
				containerID = id.Hex()
			}
		}
		if err != nil {
			return nil, nil, err
		}
		results = append(results, fiber.Map{"containerId": containerID, "schemaName": item.table.SchemaName, "rowsInserted": len(item.documents),
			"recordsAdded": item.added, "leftEmpty": item.leftEmpty})
	}
	createdPages = make([]fiber.Map, 0, len(pages))
	if len(pages) > 0 {
		documents := make([]interface{}, 0, len(pages))
		for _, page := range pages {
			documents = append(documents, page)
			createdPages = append(createdPages, fiber.Map{"id": page.ID.Hex(), "name": page.Name, "slug": page.Slug})
		}
		if _, err = utils.GetPageCollectionForProject(tenantID, projectID).InsertMany(ctx, documents); err != nil {
			return nil, nil, err
		}
	}
	return results, createdPages, nil
}

// undoLinkedImport removes only what this import created, by ID.
func undoLinkedImport(tenantID, projectID string, imports []*linkedImport, containerIDs []primitive.ObjectID, pages []models.PageModel) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	containers := utils.GetContainerCollectionForProject(tenantID, projectID)
	names := make([]string, 0, len(imports))
	if len(pages) > 0 {
		ids := make([]primitive.ObjectID, 0, len(pages))
		for _, page := range pages {
			ids = append(ids, page.ID)
		}
		if _, err := utils.GetPageCollectionForProject(tenantID, projectID).DeleteMany(ctx, bson.M{"_id": bson.M{"$in": ids}}); err != nil {
			log.Printf("Excel import cleanup: pages: %v", err)
		}
	}
	if len(containerIDs) > 0 {
		if _, err := containers.DeleteMany(ctx, bson.M{"_id": bson.M{"$in": containerIDs}}); err != nil {
			log.Printf("Excel import cleanup: schemas: %v", err)
		}
	}
	for _, item := range imports {
		names = append(names, item.table.SchemaName)
		collection := utils.GetDynamicCollectionForProject(tenantID, projectID, item.table.SchemaName)
		for start := 0; start < len(item.documents); start += excelImportInsertBatch {
			ids := bson.A{}
			for _, document := range item.documents[start:min(start+excelImportInsertBatch, len(item.documents))] {
				ids = append(ids, document.(bson.M)["_id"])
			}
			if _, err := collection.DeleteMany(ctx, bson.M{"_id": bson.M{"$in": ids}}); err != nil {
				log.Printf("Excel import cleanup: rows of %s: %v", item.table.SchemaName, err)
			}
		}
	}
	if len(containerIDs) > 0 {
		if _, err := containers.UpdateMany(ctx, bson.M{"redis.triggeredRedisCaches": bson.M{"$in": names}},
			bson.M{"$pull": bson.M{"redis.triggeredRedisCaches": bson.M{"$in": names}}}); err != nil {
			log.Printf("Excel import cleanup: cache settings: %v", err)
		}
	}
	invalidateContainerCaches(ctx, tenantID, projectID, containerCacheKeys(tenantID, projectID, containerIDs)...)
}

func importedRoutes() models.Routes {
	active := func(method string) models.RouteSpec { return models.RouteSpec{IsActive: true, Method: method} }
	return models.Routes{
		CreateDynamicModelItem:                active("POST"),
		GetAllDynamicModelItems:               active("GET"),
		CreateMultipleDynamicModelItem:        active("POST"),
		GetAllDynamicModelItemsWithPagination: active("GET"),
		GetPipeline:                           active("GET"),
		TestPipeline:                          active("POST"),
		HandleSearchDynamicModelItem:          active("GET"),
		HandleFilterDynamicModelItem:          active("GET"),
		DeleteDynamicModelItem:                active("DELETE"),
		UpdateDynamicModelItem:                active("PUT"),
		UpdateMultipleDynamicModelItem:        active("PUT"),
		GetDynamicModelItem:                   active("GET"),
		DeleteMultipleDynamicModelItem:        active("DELETE"),
		ExportDynamicModelItems:               active("GET"),
		GetItemsForSelection:                  active("GET"),
	}
}
