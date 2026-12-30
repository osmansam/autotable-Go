package repositories

import (
	"context"
	"errors"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// RecordHistoryRepository is bound to a project-specific collection by its
// caller. Filters additionally bind the event's explicit tenant/project scope.
type RecordHistoryRepository struct{ collection *mongo.Collection }

func NewRecordHistoryRepository(collection *mongo.Collection) *RecordHistoryRepository {
	return &RecordHistoryRepository{collection: collection}
}

func (r *RecordHistoryRepository) List(ctx context.Context, q models.RecordHistoryQuery) ([]models.AuditLog, int64, error) {
	if q.Page < 1 || q.Page > 100000 || q.Limit < 1 || q.Limit > 100 || q.TenantID == "" || q.ProjectID == "" {
		return nil, 0, errors.New("bounded project history scope is required")
	}
	id, err := primitive.ObjectIDFromHex(q.RecordID)
	if err != nil {
		return nil, 0, err
	}
	filter := bson.M{"tenantId": q.TenantID, "projectId": q.ProjectID, "schemaName": q.Schema, "documentIds": id, "action": bson.M{"$in": bson.A{"create", "update", "delete", "bulk_create", "bulk_update", "bulk_delete"}}}
	if !q.Since.IsZero() {
		filter["timestamp"] = bson.M{"$gte": primitive.NewDateTimeFromTime(q.Since)}
	}
	total, err := r.collection.CountDocuments(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	cursor, err := r.collection.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "timestamp", Value: -1}, {Key: "_id", Value: -1}}).SetSkip(int64(q.Page-1)*int64(q.Limit)).SetLimit(int64(q.Limit)))
	if err != nil {
		return nil, 0, err
	}
	defer cursor.Close(ctx)
	logs := []models.AuditLog{}
	err = cursor.All(ctx, &logs)
	return logs, total, err
}
