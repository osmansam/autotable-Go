package controllers

import (
	"context"
	"fmt"
	"github.com/osmansam/autotableGo/internal/websitestarter"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/mongo"
)

// The caller retains initializing=true and owns rollback until every schema and
// starter record is installed. Never copy a live project's accounts or claims.
func installWebsiteStarter(ctx context.Context, db *mongo.Database, project models.Project) error {
	bundle, err := websitestarter.Build(project)
	if err != nil {
		return err
	}
	containers := db.Collection(utils.GetProjectCollectionName(project.TenantID.Hex(), project.ID.Hex(), "containers"))
	for i := range bundle.Containers {
		c := &bundle.Containers[i]
		c.Redis = defaultContainerRedis(c.SchemaName, nil)
		if _, err = containers.InsertOne(ctx, c); err != nil {
			return fmt.Errorf("install %s schema: %w", c.SchemaName, err)
		}
		if err = utils.EnsureIndexes(ctx, c, project.TenantID.Hex(), project.ID.Hex()); err != nil {
			return err
		}
	}
	for schema, records := range bundle.Records {
		col := db.Collection(utils.GetProjectCollectionName(project.TenantID.Hex(), project.ID.Hex(), schema))
		docs := make([]interface{}, len(records))
		for i := range records {
			docs[i] = records[i]
		}
		if _, err = col.InsertMany(ctx, docs); err != nil {
			return fmt.Errorf("install %s records: %w", schema, err)
		}
	}
	return nil
}
