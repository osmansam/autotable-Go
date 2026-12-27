package utils

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var uuidRE = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

var (
	reYMDDash = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)      // YYYY-MM-DD
	reYMDSlsh = regexp.MustCompile(`^\d{4}/\d{2}/\d{2}$`)      // YYYY/MM/DD
	reMDYDash = regexp.MustCompile(`^\d{2}-\d{2}-\d{4}$`)      // MM-DD-YYYY
	reMDYSlsh = regexp.MustCompile(`^\d{2}/\d{2}/\d{4}$`)      // MM/DD/YYYY
)

// parseDateFlexible tries several layouts and also tells you if the input was
// a date-only value (no time). Date-only is parsed in UTC for consistency with MongoDB.
func parseDateFlexible(s string) (t time.Time, isDateOnly bool, err error) {
	// RFC3339 first (has timezone or Z)
	if tt, e := time.Parse(time.RFC3339, s); e == nil {
		return tt, false, nil
	}

	// "2006-01-02 15:04:05" - try as UTC first
	if tt, e := time.Parse("2006-01-02 15:04:05", s); e == nil {
		return tt, false, nil
	}

	// Date-only formats - parse in UTC
	switch {
	case reYMDDash.MatchString(s): // YYYY-MM-DD
		if tt, e := time.Parse("2006-01-02", s); e == nil {
			return tt, true, nil
		}
	case reYMDSlsh.MatchString(s): // YYYY/MM/DD
		if tt, e := time.Parse("2006/01/02", s); e == nil {
			return tt, true, nil
		}
	case reMDYDash.MatchString(s): // MM-DD-YYYY
		if tt, e := time.Parse("01-02-2006", s); e == nil {
			return tt, true, nil
		}
	case reMDYSlsh.MatchString(s): // MM/DD/YYYY
		if tt, e := time.Parse("01/02/2006", s); e == nil {
			return tt, true, nil
		}
	}

	return time.Time{}, false, errors.New("no date layout matched")
}

func BuildSearch(container *models.ContainerModel, key string) ([]bson.M, error) {
	if container == nil {
		return nil, errors.New("container is nil")
	}
	if key == "" {
		return nil, nil
	}

	km := regexp.QuoteMeta(key)

    // Clean key for numeric conversion
    cleanKey := strings.TrimSpace(key)
    cleanKey = strings.Trim(cleanKey, "\"'")

	intVal, intErr := strconv.Atoi(cleanKey)
	floatVal, floatErr := strconv.ParseFloat(cleanKey, 64)
	boolVal, boolErr := strconv.ParseBool(cleanKey)
	dateVal, dateOnly, dateErr := parseDateFlexible(cleanKey)

	var ors []bson.M

	for _, f := range container.Fields {
		ft := strings.ToLower(strings.TrimSpace(f.Type))

		// Skip hashed fields or fields with IsSearchable=false
		if f.IsHashed || !f.IsSearchable {
			continue
		}

		switch ft {
		case "string", "url":
			ors = append(ors, bson.M{
				f.Name: primitive.Regex{Pattern: ".*" + km + ".*", Options: "i"},
			})

		case "int", "autoincrementid":
			if intErr == nil {
				ors = append(ors, bson.M{f.Name: intVal})
			}

		case "float", "double", "number":
			if floatErr == nil {
				ors = append(ors, bson.M{f.Name: floatVal})
			}

		case "decimal":
			if d128, err := primitive.ParseDecimal128(key); err == nil {
				ors = append(ors, bson.M{f.Name: d128})
			}
			if floatErr == nil {
				ors = append(ors, bson.M{f.Name: floatVal})
			}

		case "bool", "boolean":
			if boolErr == nil {
				ors = append(ors, bson.M{f.Name: boolVal})
			}

		case "date", "datetime", "timestamp":
			// Always try a simple string match first (for partial searches like "11-12")
			fmt.Printf("Date field %q: trying string match for key=%q\n", f.Name, key)
			ors = append(ors, bson.M{
				f.Name: bson.M{
					"$regex":   regexp.QuoteMeta(key),
					"$options": "i",
				},
			})
			
			// If we can parse it as a full date, add normalized pattern too
			if dateErr == nil {
				// Debug logging
				fmt.Printf("Date field %q: also parsed as date=%v, dateOnly=%v\n", f.Name, dateVal, dateOnly)
				
				// Add the normalized YYYY-MM-DD format pattern
				datePattern := fmt.Sprintf("%04d-%02d-%02d", dateVal.Year(), int(dateVal.Month()), dateVal.Day())
				if datePattern != key {
					fmt.Printf("  Adding normalized pattern: %q for field %q\n", datePattern, f.Name)
					ors = append(ors, bson.M{
						f.Name: bson.M{
							"$regex":   datePattern,
							"$options": "i",
						},
					})
				}
			}

		case "objectid", "objectId":
			if id, err := primitive.ObjectIDFromHex(key); err == nil {
				ors = append(ors, bson.M{f.Name: id})
			}

		case "objectidarray", "objectIdArray":
			if id, err := primitive.ObjectIDFromHex(key); err == nil {
				// For array fields, match documents where the array contains this ObjectID
				ors = append(ors, bson.M{f.Name: id})
			}

		case "uuid":
			if uuidRE.MatchString(key) {
				ors = append(ors, bson.M{f.Name: key})
			}

		case "ip", "ipaddress", "enum":
			ors = append(ors, bson.M{f.Name: key})

		case "stringarray", "stringArray":
			// MongoDB handles array search automatically - if any element matches the regex, the document matches
			ors = append(ors, bson.M{
				f.Name: primitive.Regex{Pattern: ".*" + km + ".*", Options: "i"},
			})

		case "intarray", "intArray", "numberarray", "numberArray":
			if intErr == nil {
				// Match if array contains the integer value
				ors = append(ors, bson.M{f.Name: intVal})
			}
			if floatErr == nil {
				ors = append(ors, bson.M{f.Name: floatVal})
			}
		}
	}

	return ors, nil
}

// BuildSearchWithReferences also matches the text shown for linked records: it
// finds those records in the same project and adds their IDs to the filter.
// Links the role cannot see, or that are not searchable, are left out.
func BuildSearchWithReferences(ctx context.Context, tenantID, projectID string, container *models.ContainerModel, key, userRole string) ([]bson.M, error) {
	if container == nil {
		return nil, errors.New("container is nil")
	}
	if key == "" {
		return nil, nil
	}

	orClauses, err := BuildSearch(container, key)
	if err != nil {
		return nil, err
	}

	allowed := GetAllowedFieldNames(container.Fields, userRole)
	for _, field := range container.Fields {
		fieldType := strings.ToLower(strings.TrimSpace(field.Type))
		if fieldType != "objectid" && fieldType != "objectidarray" || field.PopulationSettings == nil || field.ObjectSchemaName == "" {
			continue
		}
		if field.IsHashed || !field.IsSearchable || !allowed[field.Name] {
			continue
		}
		conditions := referenceSearchConditions(field.PopulationSettings.PopulatedFields, key)
		if len(conditions) == 0 {
			continue
		}
		ids, err := findReferenceIDs(ctx, tenantID, projectID, field.ObjectSchemaName, conditions)
		if err != nil {
			// One unavailable collection must not break the rest of the search.
			fmt.Printf("Error querying referenced collection %s: %v\n", field.ObjectSchemaName, err)
			continue
		}
		// An empty list matches nothing, so a search without results stays
		// empty instead of dropping the filter and returning every record.
		orClauses = append(orClauses, bson.M{field.Name: bson.M{"$in": ids}})
	}

	return orClauses, nil
}

func referenceSearchConditions(fields []string, key string) []bson.M {
	cleanKey := strings.Trim(strings.TrimSpace(key), "\"'")
	intVal, intErr := strconv.Atoi(cleanKey)
	floatVal, floatErr := strconv.ParseFloat(cleanKey, 64)
	pattern := primitive.Regex{Pattern: ".*" + regexp.QuoteMeta(key) + ".*", Options: "i"}

	var conditions []bson.M
	for _, field := range fields {
		conditions = append(conditions, bson.M{field: pattern})
		if intErr == nil {
			conditions = append(conditions, bson.M{field: intVal})
		}
		if floatErr == nil {
			conditions = append(conditions, bson.M{field: floatVal})
		}
	}
	return conditions
}

// findReferenceIDs returns each ID as an ObjectID and as text, because older
// records store links either way.
func findReferenceIDs(ctx context.Context, tenantID, projectID, schemaName string, conditions []bson.M) (bson.A, error) {
	cursor, err := dynamicCollectionProvider(tenantID, projectID, schemaName).Find(ctx, bson.M{"$or": conditions},
		options.Find().SetProjection(bson.M{"_id": 1}).SetLimit(1000).SetMaxTime(2*time.Second))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	ids := bson.A{}
	for cursor.Next(ctx) {
		var record struct {
			ID primitive.ObjectID `bson:"_id"`
		}
		if err := cursor.Decode(&record); err != nil {
			continue
		}
		ids = append(ids, record.ID, record.ID.Hex())
	}
	return ids, cursor.Err()
}
