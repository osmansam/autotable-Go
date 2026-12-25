package models

import "go.mongodb.org/mongo-driver/bson/primitive"

// BindingKind defines the type of data binding for a component
type BindingKind string

const (
	BindingKindSchema   BindingKind = "schema"
	BindingKindPipeline BindingKind = "pipeline"
	BindingKindWorkflow BindingKind = "workflow"
	BindingKindApi      BindingKind = "api"
	BindingKindFunction BindingKind = "function"
)

type RuntimeValueType string

const (
	RuntimeValueTypeString      RuntimeValueType = "string"
	RuntimeValueTypeNumber      RuntimeValueType = "number"
	RuntimeValueTypeBoolean     RuntimeValueType = "boolean"
	RuntimeValueTypeDate        RuntimeValueType = "date"
	RuntimeValueTypeMonthYear   RuntimeValueType = "monthYear"
	RuntimeValueTypeDateRange   RuntimeValueType = "dateRange"
	RuntimeValueTypeStringArray RuntimeValueType = "stringArray"
	RuntimeValueTypeNumberArray RuntimeValueType = "numberArray"
	RuntimeValueTypeRecord      RuntimeValueType = "record"
)

type PageVariableDefinition struct {
	ID           string           `bson:"id" json:"id"`
	Key          string           `bson:"key" json:"key"`
	Type         RuntimeValueType `bson:"type" json:"type"`
	InitialValue interface{}      `bson:"initialValue,omitempty" json:"initialValue,omitempty"`
}

type PageFilterPlacementKind string

const (
	PageFilterPlacementNavbar PageFilterPlacementKind = "navbar"
	PageFilterPlacementCell   PageFilterPlacementKind = "cell"
)

type PageFilterPlacement struct {
	Kind   PageFilterPlacementKind `bson:"kind" json:"kind"`
	CellID string                  `bson:"cellId,omitempty" json:"cellId,omitempty"`
}

type PageFilterArraySerialization string

const (
	PageFilterArraySerializationComma  PageFilterArraySerialization = "comma"
	PageFilterArraySerializationRepeat PageFilterArraySerialization = "repeat"
)

type PageFilterDefaultPreset string

const (
	PageFilterDefaultPresetToday            PageFilterDefaultPreset = "today"
	PageFilterDefaultPresetYesterday        PageFilterDefaultPreset = "yesterday"
	PageFilterDefaultPresetTomorrow         PageFilterDefaultPreset = "tomorrow"
	PageFilterDefaultPresetCurrentMonthYear PageFilterDefaultPreset = "currentMonthYear"
	PageFilterDefaultPresetThisWeek         PageFilterDefaultPreset = "thisWeek"
	PageFilterDefaultPresetLastWeek         PageFilterDefaultPreset = "lastWeek"
	PageFilterDefaultPresetThisMonth        PageFilterDefaultPreset = "thisMonth"
	PageFilterDefaultPresetLastMonth        PageFilterDefaultPreset = "lastMonth"
	PageFilterDefaultPresetThisYear         PageFilterDefaultPreset = "thisYear"
	PageFilterDefaultPresetLastYear         PageFilterDefaultPreset = "lastYear"
)

type PageFilterDefinition struct {
	Language           string                       `bson:"language,omitempty" json:"language,omitempty"`
	ID                 string                       `bson:"id" json:"id"`
	Key                string                       `bson:"key" json:"key"`
	Label              string                       `bson:"label" json:"label"`
	Type               RuntimeValueType             `bson:"type" json:"type"`
	DefaultValue       interface{}                  `bson:"defaultValue,omitempty" json:"defaultValue,omitempty"`
	DefaultPreset      PageFilterDefaultPreset      `bson:"defaultPreset,omitempty" json:"defaultPreset,omitempty"`
	ArraySerialization PageFilterArraySerialization `bson:"arraySerialization,omitempty" json:"arraySerialization,omitempty"`
	Placement          PageFilterPlacement          `bson:"placement" json:"placement"`
}

type ComponentOutputSource struct {
	Kind     string `bson:"kind" json:"kind"`
	FilterID string `bson:"filterId,omitempty" json:"filterId,omitempty"`
	ValueKey string `bson:"valueKey,omitempty" json:"valueKey,omitempty"`
}

const (
	ComponentOutputSourceTableFilter         = "tableFilter"
	ComponentOutputSourceTableSelectedIDs    = "tableSelectedIds"
	ComponentOutputSourceTableSelectedRecord = "tableSelectedRecord"
	ComponentOutputSourceTableSearch         = "tableSearch"
	ComponentOutputSourceInfoBlockSelection  = "infoBlockSelection"
)

type ComponentOutputDefinition struct {
	ID     string                `bson:"id" json:"id"`
	Key    string                `bson:"key" json:"key"`
	Type   RuntimeValueType      `bson:"type" json:"type"`
	Source ComponentOutputSource `bson:"source" json:"source"`
}

type ParameterBinding struct {
	Source      string            `bson:"source" json:"source"`
	Value       interface{}       `bson:"value,omitempty" json:"value,omitempty"`
	FilterID    string            `bson:"filterId,omitempty" json:"filterId,omitempty"`
	VariableID  string            `bson:"variableId,omitempty" json:"variableId,omitempty"`
	ComponentID string            `bson:"componentId,omitempty" json:"componentId,omitempty"`
	OutputID    string            `bson:"outputId,omitempty" json:"outputId,omitempty"`
	Field       string            `bson:"field,omitempty" json:"field,omitempty"`
	Transform   string            `bson:"transform,omitempty" json:"transform,omitempty"`
	Input       *ParameterBinding `bson:"input,omitempty" json:"input,omitempty"`
}

const (
	ParameterBindingSourceStatic          = "static"
	ParameterBindingSourcePageFilter      = "pageFilter"
	ParameterBindingSourcePageVariable    = "pageVariable"
	ParameterBindingSourceComponentOutput = "componentOutput"
	ParameterBindingSourceSystem          = "system"
	ParameterBindingSourceDerived         = "derived"
)

// DataBinding defines how a component binds to data sources
type DataBinding struct {
	Kind         BindingKind                 `bson:"kind" json:"kind"` // "schema" | "pipeline" | "api" | "function"
	SchemaName   string                      `bson:"schemaName,omitempty" json:"schemaName,omitempty"`
	PipelineName string                      `bson:"pipelineName,omitempty" json:"pipelineName,omitempty"`
	WorkflowName string                      `bson:"workflowName,omitempty" json:"workflowName,omitempty"`
	ApiName      string                      `bson:"apiName,omitempty" json:"apiName,omitempty"`
	FunctionName string                      `bson:"functionName,omitempty" json:"functionName,omitempty"`
	Params       map[string]interface{}      `bson:"params,omitempty" json:"params,omitempty"` // Optional extra info (e.g., default filters, params)
	Parameters   map[string]ParameterBinding `bson:"parameters,omitempty" json:"parameters,omitempty"`
}

// GroupBy defines grouping configuration for table components
type GroupBy struct {
	GroupByObjectId   string `bson:"groupByObjectId,omitempty" json:"groupByObjectId,omitempty"`     // Legacy source schema / filter field.
	GroupByField      string `bson:"groupByField,omitempty" json:"groupByField,omitempty"`           // Legacy label field / filter field.
	GroupedSchemaName string `bson:"groupedSchemaName,omitempty" json:"groupedSchemaName,omitempty"` // Schema/table being grouped.
	GroupedField      string `bson:"groupedField,omitempty" json:"groupedField,omitempty"`           // Field on grouped schema used for filtering.
	SourceSchemaName  string `bson:"sourceSchemaName,omitempty" json:"sourceSchemaName,omitempty"`   // Schema used to build grouped tabs.
	SourceValueField  string `bson:"sourceValueField,omitempty" json:"sourceValueField,omitempty"`   // Value field from source items.
	SourceLabelField  string `bson:"sourceLabelField,omitempty" json:"sourceLabelField,omitempty"`   // Label field from source items.
	FilterField       string `bson:"filterField,omitempty" json:"filterField,omitempty"`             // Legacy table field filtered by each source value.
}

// TableLinkConfig defines link rendering for a table column.
type TableLinkConfig struct {
	Template   string `bson:"template,omitempty" json:"template,omitempty"`
	LabelField string `bson:"labelField,omitempty" json:"labelField,omitempty"`
	Type       string `bson:"type,omitempty" json:"type,omitempty"` // external | internal | email | phone | file
}

// ToggleBinding connects a column behavior to a table-local toggle state.
type ToggleBinding struct {
	ToggleID string `bson:"toggleId" json:"toggleId"`
	When     bool   `bson:"when" json:"when"`
}

// TableColumnConfig defines display and cell behavior for one table column.
type TableColumnConfig struct {
	Field                string                   `bson:"field" json:"field"`
	Type                 string                   `bson:"type,omitempty" json:"type,omitempty"`
	DisplayName          string                   `bson:"displayName,omitempty" json:"displayName,omitempty"`
	DateFormat           string                   `bson:"dateFormat,omitempty" json:"dateFormat,omitempty"`
	Lookup               *TableLookupLabelConfig  `bson:"lookup,omitempty" json:"lookup,omitempty"`
	ComputedLabelRules   []TableComputedLabelRule `bson:"computedLabelRules,omitempty" json:"computedLabelRules,omitempty"`
	Template             string                   `bson:"template,omitempty" json:"template,omitempty"`
	FallbackValue        string                   `bson:"fallbackValue,omitempty" json:"fallbackValue,omitempty"`
	ProgressBar          *TableProgressBarConfig  `bson:"progressBar,omitempty" json:"progressBar,omitempty"`
	CellClassName        []RowClassConfig         `bson:"cellClassName,omitempty" json:"cellClassName,omitempty"`
	Link                 *TableLinkConfig         `bson:"link,omitempty" json:"link,omitempty"`
	VisibilityToggle     *ToggleBinding           `bson:"visibilityToggle,omitempty" json:"visibilityToggle,omitempty"`
	BooleanEditToggle    *ToggleBinding           `bson:"booleanEditToggle,omitempty" json:"booleanEditToggle,omitempty"`
	BooleanDisplayToggle *ToggleBinding           `bson:"booleanDisplayToggle,omitempty" json:"booleanDisplayToggle,omitempty"`
}

// GeneratedRelationColumnsConfig expands records from a reference schema into
// Boolean membership columns backed by an array field on each table row.
type GeneratedRelationColumnsConfig struct {
	ID                string         `bson:"id" json:"id"`
	ArrayField        string         `bson:"arrayField" json:"arrayField"`
	SourceSchemaName  string         `bson:"sourceSchemaName" json:"sourceSchemaName"`
	SourceIDField     string         `bson:"sourceIdField,omitempty" json:"sourceIdField,omitempty"`
	SourceLabelField  string         `bson:"sourceLabelField" json:"sourceLabelField"`
	SourceLimit       int            `bson:"sourceLimit,omitempty" json:"sourceLimit,omitempty"`
	VisibilityToggle  *ToggleBinding `bson:"visibilityToggle,omitempty" json:"visibilityToggle,omitempty"`
	BooleanEditToggle *ToggleBinding `bson:"booleanEditToggle,omitempty" json:"booleanEditToggle,omitempty"`
}

// TableLookupLabelConfig defines display-only lookup rendering for a table column.
type TableLookupLabelConfig struct {
	SchemaName string `bson:"schemaName,omitempty" json:"schemaName,omitempty"`
	MatchField string `bson:"matchField,omitempty" json:"matchField,omitempty"`
	LabelField string `bson:"labelField,omitempty" json:"labelField,omitempty"`
}

// TableComputedLabelRule defines one frontend-computed table label rule.
type TableComputedLabelRule struct {
	Condition string `bson:"condition,omitempty" json:"condition,omitempty"`
	Value     string `bson:"value,omitempty" json:"value,omitempty"`
}

// TableProgressBarConfig defines frontend progress-bar rendering for a column.
type TableProgressBarConfig struct {
	SourceField string                      `bson:"sourceField,omitempty" json:"sourceField,omitempty"`
	Max         float64                     `bson:"max,omitempty" json:"max,omitempty"`
	MaxField    string                      `bson:"maxField,omitempty" json:"maxField,omitempty"`
	Color       string                      `bson:"color,omitempty" json:"color,omitempty"`
	TrackColor  string                      `bson:"trackColor,omitempty" json:"trackColor,omitempty"`
	Height      float64                     `bson:"height,omitempty" json:"height,omitempty"`
	Width       float64                     `bson:"width,omitempty" json:"width,omitempty"`
	ShowValue   *bool                       `bson:"showValue,omitempty" json:"showValue,omitempty"`
	ColorRules  []TableProgressBarColorRule `bson:"colorRules,omitempty" json:"colorRules,omitempty"`
}

// TableProgressBarColorRule defines one conditional bar color rule.
type TableProgressBarColorRule struct {
	Condition string `bson:"condition,omitempty" json:"condition,omitempty"`
	Color     string `bson:"color,omitempty" json:"color,omitempty"`
}

// TableRowsConfig defines row-level table behavior.
type TableRowsConfig struct {
	ClassName []RowClassConfig `bson:"className,omitempty" json:"className,omitempty"`
}

// TableNestedRowColumnConfig defines one column in an expandable nested row table.
type TableNestedRowColumnConfig struct {
	Field         string                  `bson:"field,omitempty" json:"field,omitempty"`
	DisplayName   string                  `bson:"displayName,omitempty" json:"displayName,omitempty"`
	Type          string                  `bson:"type,omitempty" json:"type,omitempty"`
	DateFormat    string                  `bson:"dateFormat,omitempty" json:"dateFormat,omitempty"`
	Lookup        *TableLookupLabelConfig `bson:"lookup,omitempty" json:"lookup,omitempty"`
	FallbackValue string                  `bson:"fallbackValue,omitempty" json:"fallbackValue,omitempty"`
}

// TableNestedRowsConfig defines expandable child rows sourced from an array field.
type TableNestedRowsConfig struct {
	Enabled bool                         `bson:"enabled,omitempty" json:"enabled,omitempty"`
	Field   string                       `bson:"field,omitempty" json:"field,omitempty"`
	Header  string                       `bson:"header,omitempty" json:"header,omitempty"`
	Columns []TableNestedRowColumnConfig `bson:"columns,omitempty" json:"columns,omitempty"`
}

// TableArrayAutoGenerateConfig records which array-table elements the designer generated.
type TableArrayAutoGenerateConfig struct {
	Columns bool `bson:"columns" json:"columns"`
	Add     bool `bson:"add" json:"add"`
	Edit    bool `bson:"edit" json:"edit"`
	Delete  bool `bson:"delete" json:"delete"`
	Reorder bool `bson:"reorder" json:"reorder"`
}

// TableArraySourceConfig turns an array field on one fetched parent record into table rows.
type TableArraySourceConfig struct {
	Enabled          bool                          `bson:"enabled,omitempty" json:"enabled,omitempty"`
	Field            string                        `bson:"field,omitempty" json:"field,omitempty"`
	RowIdentityField string                        `bson:"rowIdentityField,omitempty" json:"rowIdentityField,omitempty"`
	ParentID         *ParameterBinding             `bson:"parentId,omitempty" json:"parentId,omitempty"`
	AutoGenerate     *TableArrayAutoGenerateConfig `bson:"autoGenerate,omitempty" json:"autoGenerate,omitempty"`
}

// TableCacheConfig defines cache invalidation behavior for table mutations.
type TableCacheConfig struct {
	InvalidateKeys []string `bson:"invalidateKeys,omitempty" json:"invalidateKeys,omitempty"`
}

// TableConstantSortConfig defines a configured table sort sent with requests.
type TableConstantSortConfig struct {
	Sort string      `bson:"sort,omitempty" json:"sort,omitempty"`
	Asc  interface{} `bson:"asc,omitempty" json:"asc,omitempty"`
}

// TableFilterPanelConfig defines editable filter inputs for a table component.
type TableFilterPanelConfig struct {
	Inputs *[]ActionFormFieldConfig `bson:"inputs,omitempty" json:"inputs,omitempty"`
}

// TableBulkActionsConfig defines selectable table bulk operation behavior.
type TableBulkActionsConfig struct {
	Edit   *ActionConfig `bson:"edit,omitempty" json:"edit,omitempty"`
	Delete *ActionConfig `bson:"delete,omitempty" json:"delete,omitempty"`
}

// ToggleRequestEffect contributes one optional request-filter value for a toggle state.
type ToggleRequestEffect struct {
	Type  string      `bson:"type" json:"type"`
	Field string      `bson:"field,omitempty" json:"field,omitempty"`
	Value interface{} `bson:"value,omitempty" json:"value,omitempty"`
}

// TableToggleRequestConfig defines the request effect for both toggle states.
type TableToggleRequestConfig struct {
	On  *ToggleRequestEffect `bson:"on,omitempty" json:"on,omitempty"`
	Off *ToggleRequestEffect `bson:"off,omitempty" json:"off,omitempty"`
}

// TableToggleConfig defines one local table mode control.
type TableToggleConfig struct {
	ID           string                    `bson:"id" json:"id"`
	Label        string                    `bson:"label,omitempty" json:"label,omitempty"`
	DefaultValue bool                      `bson:"defaultValue" json:"defaultValue"`
	IsUpperSide  *bool                     `bson:"isUpperSide,omitempty" json:"isUpperSide,omitempty"`
	Request      *TableToggleRequestConfig `bson:"request,omitempty" json:"request,omitempty"`
}

// TableDragConfig controls manual row ordering for a table.
type TableDragConfig struct {
	Enabled    bool   `bson:"enabled" json:"enabled"`
	OrderField string `bson:"orderField" json:"orderField"`
}

// TableComponentConfig keeps table-specific configuration on page table components.
type TableComponentConfig struct {
	Theme                    map[string]interface{}           `bson:"theme,omitempty" json:"theme,omitempty"`
	ActionsColumnLabel       string                           `bson:"actionsColumnLabel,omitempty" json:"actionsColumnLabel,omitempty"`
	SearchPlaceholder        string                           `bson:"searchPlaceholder,omitempty" json:"searchPlaceholder,omitempty"`
	DataMode                 string                           `bson:"dataMode,omitempty" json:"dataMode,omitempty"`
	EnableSearch             *bool                            `bson:"enableSearch,omitempty" json:"enableSearch,omitempty"`
	Columns                  []TableColumnConfig              `bson:"columns,omitempty" json:"columns,omitempty"`
	DataFields               []string                         `bson:"dataFields,omitempty" json:"dataFields,omitempty"`
	GeneratedRelationColumns []GeneratedRelationColumnsConfig `bson:"generatedRelationColumns,omitempty" json:"generatedRelationColumns,omitempty"`
	Rows                     *TableRowsConfig                 `bson:"rows,omitempty" json:"rows,omitempty"`
	NestedRows               *TableNestedRowsConfig           `bson:"nestedRows,omitempty" json:"nestedRows,omitempty"`
	ArraySource              *TableArraySourceConfig          `bson:"arraySource,omitempty" json:"arraySource,omitempty"`
	Cache                    *TableCacheConfig                `bson:"cache,omitempty" json:"cache,omitempty"`
	ConstantFilters          map[string]interface{}           `bson:"constantFilters,omitempty" json:"constantFilters,omitempty"`
	ConstantSort             *TableConstantSortConfig         `bson:"constantSort,omitempty" json:"constantSort,omitempty"`
	AddButton                *ActionConfig                    `bson:"addButton,omitempty" json:"addButton,omitempty"`
	Actions                  []ActionConfig                   `bson:"actions,omitempty" json:"actions,omitempty"`
	BulkActions              *TableBulkActionsConfig          `bson:"bulkActions,omitempty" json:"bulkActions,omitempty"`
	FilterPanel              *TableFilterPanelConfig          `bson:"filterPanel,omitempty" json:"filterPanel,omitempty"`
	Toggles                  []TableToggleConfig              `bson:"toggles,omitempty" json:"toggles,omitempty"`
	Drag                     *TableDragConfig                 `bson:"drag,omitempty" json:"drag,omitempty"`
}

// RelationMatrixConfig renders records from one schema as rows and records
// from another schema as Boolean membership columns backed by an embedded array.
type RelationMatrixConfig struct {
	RowSchemaName        string                  `bson:"rowSchemaName" json:"rowSchemaName"`
	RowIDField           string                  `bson:"rowIdField" json:"rowIdField"`
	RowLabelField        string                  `bson:"rowLabelField" json:"rowLabelField"`
	ColumnSchemaName     string                  `bson:"columnSchemaName" json:"columnSchemaName"`
	ColumnIDField        string                  `bson:"columnIdField" json:"columnIdField"`
	ColumnLabelField     string                  `bson:"columnLabelField" json:"columnLabelField"`
	TargetArrayField     string                  `bson:"targetArrayField" json:"targetArrayField"`
	TargetItemMatchField string                  `bson:"targetItemMatchField" json:"targetItemMatchField"`
	ColumnLimit          int                     `bson:"columnLimit,omitempty" json:"columnLimit,omitempty"`
	FilterPanel          *TableFilterPanelConfig `bson:"filterPanel,omitempty" json:"filterPanel,omitempty"`
	Toggles              []TableToggleConfig     `bson:"toggles,omitempty" json:"toggles,omitempty"`
	VisibilityToggle     *ToggleBinding          `bson:"visibilityToggle,omitempty" json:"visibilityToggle,omitempty"`
	EditToggle           *ToggleBinding          `bson:"editToggle,omitempty" json:"editToggle,omitempty"`
}

// FormLayoutConfig controls the layout shell for form components.
type FormLayoutConfig struct {
	Variant string           `bson:"variant,omitempty" json:"variant,omitempty"`
	Columns int              `bson:"columns,omitempty" json:"columns,omitempty"`
	Areas   []FormAreaConfig `bson:"areas,omitempty" json:"areas,omitempty"`
}

// FormAreaConfig defines one named area inside a form layout.
type FormAreaConfig struct {
	Key       string `bson:"key" json:"key"`
	Title     string `bson:"title,omitempty" json:"title,omitempty"`
	Order     int    `bson:"order,omitempty" json:"order,omitempty"`
	ClassName string `bson:"className,omitempty" json:"className,omitempty"`
}

// FormFieldConfig reuses action form field metadata and adds layout placement.
type FormFieldConfig struct {
	ActionFormFieldConfig `bson:",inline"`
	Area                  string `bson:"area,omitempty" json:"area,omitempty"`
	Order                 int    `bson:"order,omitempty" json:"order,omitempty"`
	Width                 string `bson:"width,omitempty" json:"width,omitempty"`
}

// FormObjectListDisplayConfig controls how embedded list items are displayed.
type FormObjectListDisplayConfig struct {
	PrimaryField      string                     `bson:"primaryField,omitempty" json:"primaryField,omitempty"`
	PrimaryTemplate   string                     `bson:"primaryTemplate,omitempty" json:"primaryTemplate,omitempty"`
	SecondaryField    string                     `bson:"secondaryField,omitempty" json:"secondaryField,omitempty"`
	SecondaryTemplate string                     `bson:"secondaryTemplate,omitempty" json:"secondaryTemplate,omitempty"`
	RightTemplate     string                     `bson:"rightTemplate,omitempty" json:"rightTemplate,omitempty"`
	ImageField        string                     `bson:"imageField,omitempty" json:"imageField,omitempty"`
	PriceComparison   *FormPriceComparisonConfig `bson:"priceComparison,omitempty" json:"priceComparison,omitempty"`
}

// FormPriceComparisonConfig renders an original and discounted item price.
type FormPriceComparisonConfig struct {
	OriginalField   string `bson:"originalField" json:"originalField"`
	DiscountedField string `bson:"discountedField" json:"discountedField"`
	Currency        string `bson:"currency,omitempty" json:"currency,omitempty"`
	Precision       *int   `bson:"precision,omitempty" json:"precision,omitempty"`
}

// FormObjectActionConfig defines a local action for an embedded object list item.
type FormObjectActionConfig struct {
	Kind     string   `bson:"kind" json:"kind"`
	Label    string   `bson:"label,omitempty" json:"label,omitempty"`
	Icon     string   `bson:"icon,omitempty" json:"icon,omitempty"`
	Position string   `bson:"position,omitempty" json:"position,omitempty"`
	Field    string   `bson:"field,omitempty" json:"field,omitempty"`
	Min      *float64 `bson:"min,omitempty" json:"min,omitempty"`
	Max      *float64 `bson:"max,omitempty" json:"max,omitempty"`
	Step     float64  `bson:"step,omitempty" json:"step,omitempty"`
}

// FormFieldMappingConfig snapshots a field from a schema-backed selected record.
type FormFieldMappingConfig struct {
	SourceFormKey string `bson:"sourceFormKey" json:"sourceFormKey"`
	SourceField   string `bson:"sourceField" json:"sourceField"`
	TargetField   string `bson:"targetField" json:"targetField"`
	Required      bool   `bson:"required,omitempty" json:"required,omitempty"`
}

// FormObjectListMergeConfig combines newly added items with an existing matching item.
type FormObjectListMergeConfig struct {
	MatchField    string `bson:"matchField" json:"matchField"`
	QuantityField string `bson:"quantityField" json:"quantityField"`
}

// FormQuantityDiscountTierConfig defines one row quantity threshold and its discount.
type FormQuantityDiscountTierConfig struct {
	MinimumQuantity    *float64 `bson:"minimumQuantity" json:"minimumQuantity"`
	DiscountPercentage *float64 `bson:"discountPercentage" json:"discountPercentage"`
}

// FormItemCalculationConfig calculates one embedded item field.
type FormItemCalculationConfig struct {
	Operation           string                           `bson:"operation" json:"operation"`
	Inputs              []string                         `bson:"inputs" json:"inputs"`
	OriginalTargetField string                           `bson:"originalTargetField,omitempty" json:"originalTargetField,omitempty"`
	TargetField         string                           `bson:"targetField" json:"targetField"`
	MinimumQuantity     *float64                         `bson:"minimumQuantity,omitempty" json:"minimumQuantity,omitempty"`
	DiscountPercentage  *float64                         `bson:"discountPercentage,omitempty" json:"discountPercentage,omitempty"`
	DiscountMessage     string                           `bson:"discountMessage,omitempty" json:"discountMessage,omitempty"`
	DiscountTiers       []FormQuantityDiscountTierConfig `bson:"discountTiers,omitempty" json:"discountTiers,omitempty"`
	Precision           *int                             `bson:"precision,omitempty" json:"precision,omitempty"`
}

// FormValueFormatConfig controls presentation without changing persisted numbers.
type FormValueFormatConfig struct {
	Style     string `bson:"style,omitempty" json:"style,omitempty"`
	Currency  string `bson:"currency,omitempty" json:"currency,omitempty"`
	Precision *int   `bson:"precision,omitempty" json:"precision,omitempty"`
}

// FormSummaryConfig calculates and renders a parent form summary.
type FormSummaryConfig struct {
	Key           string                 `bson:"key" json:"key"`
	Label         string                 `bson:"label,omitempty" json:"label,omitempty"`
	Area          string                 `bson:"area,omitempty" json:"area,omitempty"`
	Order         int                    `bson:"order,omitempty" json:"order,omitempty"`
	Operation     string                 `bson:"operation" json:"operation"`
	ObjectListKey string                 `bson:"objectListKey,omitempty" json:"objectListKey,omitempty"`
	SourceField   string                 `bson:"sourceField" json:"sourceField"`
	TargetField   string                 `bson:"targetField" json:"targetField"`
	Format        *FormValueFormatConfig `bson:"format,omitempty" json:"format,omitempty"`
}

// FormActionConfig defines an action attached to the form itself.
type FormActionConfig struct {
	Kind                 string   `bson:"kind" json:"kind"`
	Label                string   `bson:"label,omitempty" json:"label,omitempty"`
	ButtonName           string   `bson:"buttonName,omitempty" json:"buttonName,omitempty"`
	Area                 string   `bson:"area,omitempty" json:"area,omitempty"`
	TargetObjectList     string   `bson:"targetObjectList,omitempty" json:"targetObjectList,omitempty"`
	SourceFields         []string `bson:"sourceFields,omitempty" json:"sourceFields,omitempty"`
	ClearSourceFields    []string `bson:"clearSourceFields,omitempty" json:"clearSourceFields,omitempty"`
	PreserveSourceFields []string `bson:"preserveSourceFields,omitempty" json:"preserveSourceFields,omitempty"`
	Enabled              *bool    `bson:"enabled,omitempty" json:"enabled,omitempty"`
	Order                int      `bson:"order,omitempty" json:"order,omitempty"`
}

// FormObjectListConfig describes an embedded object array rendered inside a form.
type FormObjectListConfig struct {
	Key              string                       `bson:"key" json:"key"`
	Title            string                       `bson:"title,omitempty" json:"title,omitempty"`
	Area             string                       `bson:"area,omitempty" json:"area,omitempty"`
	Source           string                       `bson:"source,omitempty" json:"source,omitempty"`
	ItemFields       []string                     `bson:"itemFields,omitempty" json:"itemFields,omitempty"`
	MergeOnAdd       *FormObjectListMergeConfig   `bson:"mergeOnAdd,omitempty" json:"mergeOnAdd,omitempty"`
	FieldMappings    []FormFieldMappingConfig     `bson:"fieldMappings,omitempty" json:"fieldMappings,omitempty"`
	ItemCalculations []FormItemCalculationConfig  `bson:"itemCalculations,omitempty" json:"itemCalculations,omitempty"`
	AddAction        *FormActionConfig            `bson:"addAction,omitempty" json:"addAction,omitempty"`
	Display          *FormObjectListDisplayConfig `bson:"display,omitempty" json:"display,omitempty"`
	Actions          []FormObjectActionConfig     `bson:"actions,omitempty" json:"actions,omitempty"`
}

// FormSubmitConfig controls final form submission.
type FormSubmitConfig struct {
	Mode              string                 `bson:"mode,omitempty" json:"mode,omitempty"`
	ButtonName        string                 `bson:"buttonName,omitempty" json:"buttonName,omitempty"`
	ConstantValues    map[string]interface{} `bson:"constantValues,omitempty" json:"constantValues,omitempty"`
	BulkObjectListKey string                 `bson:"bulkObjectListKey,omitempty" json:"bulkObjectListKey,omitempty"`
	WorkflowSchema    string                 `bson:"workflowSchema,omitempty" json:"workflowSchema,omitempty"`
	WorkflowName      string                 `bson:"workflowName,omitempty" json:"workflowName,omitempty"`
}

// FormComponentConfig keeps form-specific configuration on page form components.
type FormComponentConfig struct {
	Title       string                 `bson:"title,omitempty" json:"title,omitempty"`
	SchemaName  string                 `bson:"schemaName" json:"schemaName"`
	Layout      *FormLayoutConfig      `bson:"layout,omitempty" json:"layout,omitempty"`
	Fields      []FormFieldConfig      `bson:"fields,omitempty" json:"fields,omitempty"`
	ObjectLists []FormObjectListConfig `bson:"objectLists,omitempty" json:"objectLists,omitempty"`
	Summaries   []FormSummaryConfig    `bson:"summaries,omitempty" json:"summaries,omitempty"`
	Actions     []FormActionConfig     `bson:"actions,omitempty" json:"actions,omitempty"`
	Submit      *FormSubmitConfig      `bson:"submit,omitempty" json:"submit,omitempty"`
}

// ComponentType defines the type of component
type ComponentType string

const (
	ComponentTypeTable              ComponentType = "table"
	ComponentTypeTabPanel           ComponentType = "tabPanel" // tabPanel with embedded tabs
	ComponentTypeForm               ComponentType = "form"
	ComponentTypeText               ComponentType = "text"
	ComponentTypeCustom             ComponentType = "custom"
	ComponentTypeInfoBlocks         ComponentType = "infoBlocks"
	ComponentTypeDistributionBlocks ComponentType = "distributionBlocks"
	ComponentTypeRelationMatrix     ComponentType = "relationMatrix"

	// Chart Types - Specific chart components
	ComponentTypeBarChart           ComponentType = "barChart"           // Bar Chart
	ComponentTypeLineChart          ComponentType = "lineChart"          // Line Chart
	ComponentTypePieChart           ComponentType = "pieChart"           // Pie Chart
	ComponentTypeAreaChart          ComponentType = "areaChart"          // Area Chart
	ComponentTypeRadarChart         ComponentType = "radarChart"         // Radar Chart
	ComponentTypeHeatmapChart       ComponentType = "heatmapChart"       // Heat Map
	ComponentTypeScatterChart       ComponentType = "scatterChart"       // Scatter Plot
	ComponentTypeFunnelChart        ComponentType = "funnelChart"        // Funnel Chart
	ComponentTypeSankeyChart        ComponentType = "sankeyChart"        // Sankey Diagram
	ComponentTypeSunburstChart      ComponentType = "sunburstChart"      // Sunburst Chart
	ComponentTypeTreemapChart       ComponentType = "treemapChart"       // Tree Map
	ComponentTypeCalendarChart      ComponentType = "calendarChart"      // Calendar Chart
	ComponentTypeBumpChart          ComponentType = "bumpChart"          // Bump Chart
	ComponentTypeStreamChart        ComponentType = "streamChart"        // Stream Chart
	ComponentTypeWaffleChart        ComponentType = "waffleChart"        // Waffle Chart
	ComponentTypeCirclePackingChart ComponentType = "circlePackingChart" // Circle Packing
)

// InfoBlocksConfig defines the card group configuration stored in component props.
type InfoBlocksConfig struct {
	Source string                `bson:"source,omitempty" json:"source,omitempty"`
	Items  []InfoBlockItemConfig `bson:"items,omitempty" json:"items,omitempty"`
}

// InfoBlockItemConfig defines one information card in an infoBlocks component.
type InfoBlockItemConfig struct {
	Title            string                 `bson:"title,omitempty" json:"title,omitempty"`
	Value            string                 `bson:"value,omitempty" json:"value,omitempty"`
	Footer           string                 `bson:"footer,omitempty" json:"footer,omitempty"`
	Color            string                 `bson:"color,omitempty" json:"color,omitempty"`
	TitleColorRules  []InfoBlockColorRule   `bson:"titleColorRules,omitempty" json:"titleColorRules,omitempty"`
	FooterColorRules []InfoBlockColorRule   `bson:"footerColorRules,omitempty" json:"footerColorRules,omitempty"`
	ClickValues      map[string]interface{} `bson:"clickValues,omitempty" json:"clickValues,omitempty"`
}

// InfoBlockColorRule defines conditional text color behavior for an info block.
type InfoBlockColorRule struct {
	Condition string `bson:"condition,omitempty" json:"condition,omitempty"`
	Color     string `bson:"color,omitempty" json:"color,omitempty"`
}

// DistributionBlocksConfig defines metric tiles with progress rows stored in component props.
type DistributionBlocksConfig struct {
	Source string                        `bson:"source,omitempty" json:"source,omitempty"`
	Items  []DistributionBlockItemConfig `bson:"items,omitempty" json:"items,omitempty"`
}

// DistributionBlockItemConfig defines one metric/progress item in a distributionBlocks component.
type DistributionBlockItemConfig struct {
	Label   string `bson:"label,omitempty" json:"label,omitempty"`
	Value   string `bson:"value,omitempty" json:"value,omitempty"`
	Percent string `bson:"percent,omitempty" json:"percent,omitempty"`
	Color   string `bson:"color,omitempty" json:"color,omitempty"`
}

// TabPanelTab represents a tab inside a tabPanel component
type TabPanelTab struct {
	Title      string           `bson:"title" json:"title"`
	Icon       string           `bson:"icon,omitempty" json:"icon,omitempty"`
	Components []ComponentBlock `bson:"components" json:"components"`
}

// ComponentBlock represents a single component with its data binding and configuration
type ComponentBlock struct {
	RequestBindings map[string]PageRequestConnection `bson:"requestBindings,omitempty" json:"requestBindings,omitempty"`
	ID              string                           `bson:"id" json:"id"`
	StateKey        string                           `bson:"stateKey,omitempty" json:"stateKey,omitempty"`
	Type            ComponentType                    `bson:"type" json:"type"`
	Title           string                           `bson:"title,omitempty" json:"title,omitempty"`
	Order           int                              `bson:"order,omitempty" json:"order,omitempty"` // order inside grid cell or section
	DataBinding     *DataBinding                     `bson:"dataBinding,omitempty" json:"dataBinding,omitempty"`
	Outputs         []ComponentOutputDefinition      `bson:"outputs,omitempty" json:"outputs,omitempty"`
	GroupBy         *GroupBy                         `bson:"groupBy,omitempty" json:"groupBy,omitempty"`               // Grouping configuration for table components
	Table           *TableComponentConfig            `bson:"table,omitempty" json:"table,omitempty"`                   // Table-specific display, row, link, and cache config
	RelationMatrix  *RelationMatrixConfig            `bson:"relationMatrix,omitempty" json:"relationMatrix,omitempty"` // Inverse array-membership matrix config
	Form            *FormComponentConfig             `bson:"form,omitempty" json:"form,omitempty"`                     // Form-specific field layout, actions, and embedded object lists
	IsAuthorized    bool                             `bson:"isAuthorized,omitempty" json:"isAuthorized,omitempty"`     // Component-level auth (optional)
	AuthorizeRole   []string                         `bson:"authorizeRole,omitempty" json:"authorizeRole,omitempty"`   // Component-level roles
	Props           map[string]interface{}           `bson:"props,omitempty" json:"props,omitempty"`                   // Free-form config (columns, chart type, etc.)
	Tabs            []TabPanelTab                    `bson:"tabs,omitempty" json:"tabs,omitempty"`                     // For tabPanel type components
}

// GridCell represents a cell in a grid layout
type GridCell struct {
	ID         string           `bson:"id" json:"id"`
	Row        int              `bson:"row" json:"row"`                             // 1-based row index
	Column     int              `bson:"column" json:"column"`                       // 1-based column index
	RowSpan    int              `bson:"rowSpan,omitempty" json:"rowSpan,omitempty"` // Number of rows to span
	ColSpan    int              `bson:"colSpan,omitempty" json:"colSpan,omitempty"` // Number of columns to span
	Components []ComponentBlock `bson:"components" json:"components"`               // Multiple components allowed in one cell (stacked)
}

// GridSection represents a grid layout container
type GridSection struct {
	Columns int        `bson:"columns" json:"columns"`             // e.g. 1, 2, 3
	Gap     int        `bson:"gap,omitempty" json:"gap,omitempty"` // px or your unit
	Cells   []GridCell `bson:"cells" json:"cells"`
}

// Tab represents a single tab in a tabs container
type Tab struct {
	ID       string    `bson:"id" json:"id"`
	Label    string    `bson:"label" json:"label"`
	Icon     string    `bson:"icon,omitempty" json:"icon,omitempty"`
	Order    int       `bson:"order" json:"order"`
	Sections []Section `bson:"sections" json:"sections"` // Each tab has its own layout sections
}

// TabsSection represents a tabs container
type TabsSection struct {
	Tabs []Tab `bson:"tabs" json:"tabs"`
}

// SectionType defines the type of section
type SectionType string

const (
	SectionTypeGrid      SectionType = "grid"
	SectionTypeComponent SectionType = "component"
	SectionTypeTabs      SectionType = "tabs"
)

// Section represents a layout section (grid, tabs, or single component)
// Supports both nested structure (Grid/Tabs/Component) and flat structure (direct grid properties)
type Section struct {
	ID    string      `bson:"id,omitempty" json:"id,omitempty"`     // for frontend references
	Type  SectionType `bson:"type,omitempty" json:"type,omitempty"` // "grid" | "tabs" | "component"
	Order int         `bson:"order,omitempty" json:"order,omitempty"`

	// Nested structure (preferred)
	Grid      *GridSection    `bson:"grid,omitempty" json:"grid,omitempty"`
	Tabs      *TabsSection    `bson:"tabs,omitempty" json:"tabs,omitempty"`
	Component *ComponentBlock `bson:"component,omitempty" json:"component,omitempty"`

	// Flat structure (for backward compatibility) - acts as implicit grid
	Columns int        `bson:"columns,omitempty" json:"columns,omitempty"`
	Gap     int        `bson:"gap,omitempty" json:"gap,omitempty"`
	Cells   []GridCell `bson:"cells,omitempty" json:"cells,omitempty"`
}

type PageNavigatorMode string

const (
	PageNavigatorModeAutomatic PageNavigatorMode = "automatic"
	PageNavigatorModeCustom    PageNavigatorMode = "custom"
)

type PageNavigatorDestinationType string

const (
	PageNavigatorDestinationPage     PageNavigatorDestinationType = "page"
	PageNavigatorDestinationExternal PageNavigatorDestinationType = "external"
)

type PageNavigatorDestination struct {
	Type   PageNavigatorDestinationType `bson:"type" json:"type"`
	PageID string                       `bson:"pageId,omitempty" json:"pageId,omitempty"`
	URL    string                       `bson:"url,omitempty" json:"url,omitempty"`
}

type PageNavigatorOverride struct {
	PageID string `bson:"pageId" json:"pageId"`
	Label  string `bson:"label,omitempty" json:"label,omitempty"`
	Hidden bool   `bson:"hidden,omitempty" json:"hidden,omitempty"`
}

type PageNavigatorAdditionalItem struct {
	ID           string                   `bson:"id" json:"id"`
	Label        string                   `bson:"label" json:"label"`
	Destination  PageNavigatorDestination `bson:"destination" json:"destination"`
	OpenInNewTab bool                     `bson:"openInNewTab,omitempty" json:"openInNewTab,omitempty"`
}

type PageNavigatorConfig struct {
	Enabled         bool                          `bson:"enabled" json:"enabled"`
	Mode            PageNavigatorMode             `bson:"mode" json:"mode"`
	ShowHome        bool                          `bson:"showHome" json:"showHome"`
	HomeLabel       string                        `bson:"homeLabel,omitempty" json:"homeLabel,omitempty"`
	Overrides       []PageNavigatorOverride       `bson:"overrides,omitempty" json:"overrides,omitempty"`
	AdditionalItems []PageNavigatorAdditionalItem `bson:"additionalItems,omitempty" json:"additionalItems,omitempty"`
}

// PageModel represents a page with hierarchical structure, auth, and layout
type PageModel struct {
	Theme           map[string]interface{}   `bson:"theme,omitempty" json:"theme,omitempty"`
	Requests        []PageRequestDefinition  `bson:"requests,omitempty" json:"requests,omitempty"`
	ID              primitive.ObjectID       `bson:"_id,omitempty" json:"id,omitempty"`
	Name            string                   `bson:"name" json:"name" validate:"required"`
	Icon            string                   `bson:"icon,omitempty" json:"icon,omitempty"`
	Slug            string                   `bson:"slug,omitempty" json:"slug,omitempty"` // e.g. "rewards", "rewards/members"
	ParentPageID    *primitive.ObjectID      `bson:"parentPageId,omitempty" json:"parentPageId,omitempty"`
	Order           int                      `bson:"order,omitempty" json:"order,omitempty"`                 // order in sidebar under same parent
	IsGroupOnly     bool                     `bson:"isGroupOnly" json:"isGroupOnly"`                         // If true → used as parent group in sidebar, but no direct route
	IsOnSidebar     *bool                    `bson:"isOnSidebar,omitempty" json:"isOnSidebar,omitempty"`     // If false → route exists but is hidden from sidebar navigation
	IsMainPage      bool                     `bson:"isMainPage,omitempty" json:"isMainPage,omitempty"`       // If true → first page opened after login
	IsAuthenticated bool                     `bson:"isAuthenticated" json:"isAuthenticated"`                 // Page-level authentication
	IsAuthorized    bool                     `bson:"isAuthorized" json:"isAuthorized"`                       // Page-level authorization
	AuthorizeRole   []string                 `bson:"authorizeRole,omitempty" json:"authorizeRole,omitempty"` // Page-level roles
	Variables       []PageVariableDefinition `bson:"variables,omitempty" json:"variables,omitempty"`
	Filters         []PageFilterDefinition   `bson:"filters,omitempty" json:"filters,omitempty"`
	PageNavigator   *PageNavigatorConfig     `bson:"pageNavigator,omitempty" json:"pageNavigator,omitempty"`
	Sections        []Section                `bson:"sections,omitempty" json:"sections,omitempty"` // Layout: list of top-level sections
	SubPage         *PageModel               `bson:"subPage,omitempty" json:"subPage,omitempty"`   // Nested subpage (alternative to ParentPageID)
}
