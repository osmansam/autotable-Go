package repositories

import (
	"context"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
)

type ProjectDomainRepository struct{ db *mongo.Database }

func NewProjectDomainRepository(db *mongo.Database) *ProjectDomainRepository {
	return &ProjectDomainRepository{db: db}
}
func (r *ProjectDomainRepository) Database() *mongo.Database { return r.db }
func (r *ProjectDomainRepository) EnsureIndexes(ctx context.Context) error {
	indexes := map[string][]mongo.IndexModel{
		"project_domain_authorities": {
			{Keys: bson.D{{Key: "providerTargetKey", Value: 1}}, Options: options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{"providerTargetKey": bson.M{"$type": "string"}})},
			{Keys: bson.D{{Key: "sources.schemaId", Value: 1}}},
			{Keys: bson.D{{Key: "credentialIds", Value: 1}}},
		},
		"project_domain_legacy_operations": {{Keys: bson.D{{Key: "targetId", Value: 1}, {Key: "outcome", Value: 1}}}, {Keys: bson.D{{Key: "targetId", Value: 1}, {Key: "outcome", Value: 1}, {Key: "_id", Value: 1}}}, {Keys: bson.D{{Key: "targetId", Value: 1}, {Key: "_id", Value: 1}}}},
		"project_domains": {
			{Keys: bson.D{{Key: "hostname", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "tenantId", Value: 1}, {Key: "projectId", Value: 1}, {Key: "status", Value: 1}}},
			{Keys: bson.D{{Key: "reservationExpiresAt", Value: 1}}},
			{Keys: bson.D{{Key: "deploymentTargetId", Value: 1}, {Key: "hostname", Value: 1}, {Key: "_id", Value: 1}}},
		},
		"project_domain_jobs":       {{Keys: bson.D{{Key: "status", Value: 1}, {Key: "dueAt", Value: 1}, {Key: "leaseUntil", Value: 1}}}, {Keys: bson.D{{Key: "domainId", Value: 1}, {Key: "status", Value: 1}}}},
		"project_domain_operations": {{Keys: bson.D{{Key: "targetId", Value: 1}, {Key: "outcome", Value: 1}, {Key: "_id", Value: 1}}}, {Keys: bson.D{{Key: "targetId", Value: 1}, {Key: "_id", Value: 1}}}, {Keys: bson.D{{Key: "domainId", Value: 1}, {Key: "outcome", Value: 1}}}, {Keys: bson.D{{Key: "jobId", Value: 1}, {Key: "leaseId", Value: 1}, {Key: "kind", Value: 1}}, Options: options.Index().SetUnique(true)}},
		"project_domain_requests":   {{Keys: bson.D{{Key: "tenantId", Value: 1}, {Key: "kind", Value: 1}, {Key: "at", Value: 1}, {Key: "projectId", Value: 1}}}, {Keys: bson.D{{Key: "at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(7200)}},
	}
	for name, definitions := range indexes {
		if _, err := r.db.Collection(name, options.Collection().SetWriteConcern(writeconcern.Majority())).Indexes().CreateMany(ctx, definitions); err != nil {
			return err
		}
	}
	return nil
}

func domainFilter(scope models.DomainScope) bson.M {
	return bson.M{"tenantId": scope.TenantID, "projectId": scope.ProjectID}
}
