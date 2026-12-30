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

func EnsureManagementSSOIndexes(ctx context.Context, db *mongo.Database) error {
	indexes := map[string][]mongo.IndexModel{
		"management_sso_connections": {{Keys: bson.D{{Key: "tenantId", Value: 1}}, Options: options.Index().SetUnique(true)}},
		"management_sso_identities": {
			{Keys: bson.D{{Key: "connectionId", Value: 1}, {Key: "subject", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "tenantId", Value: 1}, {Key: "userId", Value: 1}}, Options: options.Index().SetUnique(true)},
		},
		"management_sso_flows": {{Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)}},
	}
	for collection, definitions := range indexes {
		if _, err := db.Collection(collection).Indexes().CreateMany(ctx, definitions); err != nil {
			return err
		}
	}
	return nil
}

func (r *AuthSessionRepository) validateManagementSSO(ctx context.Context, session models.AuthSession, user *models.User) error {
	e := session.ManagementAuthEvidence
	if e.SSOConnectionID == "" {
		if e.SSOIdentityID != "" || e.SSOConnectionVersion != 0 || e.SSOAccountVersion != 0 {
			return ErrManagementSessionInvalid
		}
		return nil
	}
	connection, err := primitive.ObjectIDFromHex(e.SSOConnectionID)
	if err != nil {
		return ErrManagementSessionInvalid
	}
	identity, err := primitive.ObjectIDFromHex(e.SSOIdentityID)
	if err != nil {
		return ErrManagementSessionInvalid
	}
	tenant, err := primitive.ObjectIDFromHex(session.TenantID)
	if err != nil || user.AccountVersion != e.SSOAccountVersion {
		return ErrManagementSessionInvalid
	}
	db := r.collection.Database()
	for collection, filter := range map[string]bson.M{
		"management_sso_connections": {"_id": connection, "tenantId": tenant, "enabled": true, "version": e.SSOConnectionVersion},
		"management_sso_identities":  {"_id": identity, "connectionId": connection, "tenantId": tenant, "userId": user.ID},
		"tenant_memberships":         {"tenantId": tenant, "userId": user.ID, "status": models.MembershipStatusActive},
		"tenants":                    {"_id": tenant, "isActive": true},
	} {
		err := db.Collection(collection).FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
		if errors.Is(err, mongo.ErrNoDocuments) {
			return ErrManagementSessionInvalid
		}
		if err != nil {
			return err
		}
	}
	return nil
}
