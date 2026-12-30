package repositories

import (
	"context"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

type ManagementMFARepository struct{ db *mongo.Database }

func NewManagementMFARepository(db *mongo.Database) *ManagementMFARepository {
	return &ManagementMFARepository{db: db}
}

func (r *ManagementMFARepository) Load(ctx context.Context, id primitive.ObjectID) (*models.User, error) {
	return NewManagementAccountRepository(r.db).GetByID(ctx, id)
}

func (r *ManagementMFARepository) CompareAndSwap(ctx context.Context, id primitive.ObjectID, revision int64, state models.ManagementMFAState) error {
	filter := bson.M{"_id": id, "isActive": true, "mfa.revision": revision}
	if revision == 0 {
		filter["mfa.revision"] = bson.M{"$in": bson.A{int64(0), nil}}
	}
	result, err := r.db.Collection("users").UpdateOne(ctx, filter, bson.M{"$set": bson.M{"mfa": state, "updatedAt": time.Now().UTC()}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return models.ErrManagementMFAConflict
	}
	return nil
}

// Read the live account generation on access AND refresh. A concurrent session
// issued using old authentication evidence is unusable even if insertion raced
// a factor change; it cannot be silently upgraded to the new generation.
func (r *AuthSessionRepository) validateManagementMFA(ctx context.Context, session models.AuthSession) error {
	id, err := primitive.ObjectIDFromHex(session.UserID)
	if err != nil {
		return ErrManagementSessionInvalid
	}
	user, err := NewManagementAccountRepository(r.collection.Database()).GetByID(ctx, id)
	if err == mongo.ErrNoDocuments {
		return ErrManagementSessionInvalid
	}
	if err != nil {
		return err
	}
	if !user.IsActive || session.MFAVersion != user.MFA.Version || session.MFAVerified != user.MFA.Enabled {
		return ErrManagementSessionInvalid
	}
	return r.validateManagementSSO(ctx, session, user)
}
