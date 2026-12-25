package repositories

import (
	"context"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// EnsureProjectIndexes makes a project slug unique within its tenant, so two
// simultaneous creations cannot both claim the same address. The build fails,
// without changing any data, while duplicate slugs already exist.
func EnsureProjectIndexes(ctx context.Context, db *mongo.Database) error {
	_, err := db.Collection("projects").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "tenantId", Value: 1}, {Key: "slug", Value: 1}},
		Options: options.Index().SetName("project_tenant_slug_unique").SetUnique(true),
	})
	return err
}
