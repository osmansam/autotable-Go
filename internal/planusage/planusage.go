// Package planusage measures what a workspace uses of its plan. It takes an
// explicit database and never reads application settings, so the operator
// command can use it safely.
package planusage

import (
	"context"
	"fmt"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const monthlyCollection = "tenant_monthly_usage"

// Item is one measured limit. Limit is models.Unlimited when there is none.
type Item struct {
	Key   string `json:"key"`
	Used  int64  `json:"used"`
	Limit int64  `json:"limit"`
}

func monthKey(tenantID primitive.ObjectID, now time.Time) string {
	return tenantID.Hex() + ":" + now.UTC().Format("2006-01")
}

// NextMonth is when monthly counts start again.
func NextMonth(now time.Time) time.Time {
	now = now.UTC()
	return time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

// CountWebsiteAI adds one website AI request to the workspace's current month.
func CountWebsiteAI(ctx context.Context, db *mongo.Database, tenantID primitive.ObjectID, now time.Time) error {
	_, err := db.Collection(monthlyCollection).UpdateOne(ctx, bson.M{"_id": monthKey(tenantID, now)},
		bson.M{"$inc": bson.M{"websiteAi": int64(1)}, "$setOnInsert": bson.M{"tenantId": tenantID}}, options.Update().SetUpsert(true))
	return err
}

// Measure reads current usage. It changes nothing.
func Measure(ctx context.Context, db *mongo.Database, tenantID primitive.ObjectID, limits models.PlanLimits, now time.Time) ([]Item, error) {
	// Deactivated projects count: they keep their data and can be turned on again.
	projectIDs, err := db.Collection("projects").Distinct(ctx, "_id", bson.M{"tenantId": tenantID})
	if err != nil {
		return nil, err
	}
	builders, err := countBuilders(ctx, db, tenantID)
	if err != nil {
		return nil, err
	}
	records, err := countRecords(ctx, db, tenantID, projectIDs)
	if err != nil {
		return nil, err
	}
	var month struct {
		WebsiteAI int64 `bson:"websiteAi"`
	}
	err = db.Collection(monthlyCollection).FindOne(ctx, bson.M{"_id": monthKey(tenantID, now)}).Decode(&month)
	if err != nil && err != mongo.ErrNoDocuments {
		return nil, err
	}
	return []Item{
		{"projects", int64(len(projectIDs)), limits.Projects},
		{"builders", builders, limits.Builders},
		{"records", records, limits.Records},
		{"websiteAi", month.WebsiteAI, limits.WebsiteAI},
	}, nil
}

// countBuilders counts each person once, however many projects they work on.
func countBuilders(ctx context.Context, db *mongo.Database, tenantID primitive.ObjectID) (int64, error) {
	active := bson.M{"tenantId": tenantID, "status": models.MembershipStatusActive}
	members, err := db.Collection("tenant_memberships").Distinct(ctx, "userId", active)
	if err != nil || len(members) == 0 {
		return 0, err
	}
	managers, err := db.Collection("tenant_memberships").Distinct(ctx, "userId", bson.M{"tenantId": tenantID, "status": models.MembershipStatusActive,
		"roles": bson.M{"$in": []string{models.TenantRoleOwner, models.TenantRoleAdmin}}})
	if err != nil {
		return 0, err
	}
	editors, err := db.Collection("project_memberships").Distinct(ctx, "userId", bson.M{"tenantId": tenantID, "status": models.MembershipStatusActive,
		"userId": bson.M{"$in": members}, "roles": bson.M{"$in": []string{models.ProjectRoleAdmin, models.ProjectRoleDeveloper, models.ProjectRoleEditor}}})
	if err != nil {
		return 0, err
	}
	people := map[interface{}]struct{}{}
	for _, id := range append(managers, editors...) {
		people[id] = struct{}{}
	}
	return int64(len(people)), nil
}

func countRecords(ctx context.Context, db *mongo.Database, tenantID primitive.ObjectID, projectIDs []interface{}) (int64, error) {
	var total int64
	for _, value := range projectIDs {
		projectID, ok := value.(primitive.ObjectID)
		if !ok {
			return 0, fmt.Errorf("unexpected project id type %T", value)
		}
		// Same naming as utils.GetProjectCollectionName.
		prefix := fmt.Sprintf("tenant_%s_project_%s_", tenantID.Hex(), projectID.Hex())
		// App users and roles are not records.
		schemas, err := db.Collection(prefix+"containers").Distinct(ctx, "schemaName",
			bson.M{"isAuthContainer": bson.M{"$ne": true}, "schemaName": bson.M{"$nin": []string{"auth", "role"}}})
		if err != nil {
			return 0, err
		}
		for _, schema := range schemas {
			name, ok := schema.(string)
			if !ok || name == "" {
				continue
			}
			// Collection metadata: fast, and exact enough for a plan limit.
			count, err := db.Collection(prefix + name).EstimatedDocumentCount(ctx)
			if err != nil {
				return 0, err
			}
			total += count
		}
	}
	return total, nil
}
