package repositories

import (
	"context"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func EnsureTenantSecurityIndexes(ctx context.Context, db *mongo.Database) error {
	_, err := db.Collection("tenant_security_events").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "tenantId", Value: 1}, {Key: "_id", Value: -1}}},
		{Keys: bson.D{{Key: "tenantId", Value: 1}, {Key: "version", Value: 1}}, Options: options.Index().SetUnique(true)},
	})
	return err
}
