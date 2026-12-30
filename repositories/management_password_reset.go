package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readconcern"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
)

var ErrPasswordResetInvalid = errors.New("password reset link is invalid or expired")

type ManagementPasswordResetRepository struct{ db *mongo.Database }

func NewManagementPasswordResetRepository(db *mongo.Database) *ManagementPasswordResetRepository {
	return &ManagementPasswordResetRepository{db: db}
}

func (r *ManagementPasswordResetRepository) collection() *mongo.Collection {
	return r.db.Collection("management_password_resets")
}

func (r *ManagementPasswordResetRepository) EnsureIndexes(ctx context.Context) error {
	_, err := r.collection().Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "tokenHash", Value: 1}}, Options: options.Index().SetUnique(true).SetSparse(true)},
		{Keys: bson.D{{Key: "purgeAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
		{Keys: bson.D{{Key: "mailStatus", Value: 1}, {Key: "nextAttemptAt", Value: 1}}},
	})
	return err
}

// FindAccount returns nil unless exactly one active password account matches.
func (r *ManagementPasswordResetRepository) FindAccount(ctx context.Context, email string) (*models.User, error) {
	cursor, err := r.db.Collection("users").Find(ctx, ManagementEmailLookup(email), options.Find().SetLimit(2))
	if err != nil {
		return nil, err
	}
	var accounts []managementAccountPassword
	if err := cursor.All(ctx, &accounts); err != nil {
		return nil, err
	}
	if len(accounts) != 1 || accounts[0].PasswordHash == "" || !accounts[0].IsActive {
		return nil, nil
	}
	user := accounts[0].User
	user.NormalizedEmail = models.NormalizeManagementEmail(user.Email)
	return &user, nil
}

func (r *ManagementPasswordResetRepository) Get(ctx context.Context, user primitive.ObjectID) (*models.ManagementPasswordReset, error) {
	return r.findOne(ctx, bson.M{"_id": user})
}

func (r *ManagementPasswordResetRepository) FindToken(ctx context.Context, tokenHash string, now time.Time) (*models.ManagementPasswordReset, error) {
	return r.findOne(ctx, bson.M{"tokenHash": tokenHash, "expiresAt": bson.M{"$gt": now}})
}

func (r *ManagementPasswordResetRepository) findOne(ctx context.Context, filter bson.M) (*models.ManagementPasswordReset, error) {
	var reset models.ManagementPasswordReset
	err := r.collection().FindOne(ctx, filter).Decode(&reset)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return &reset, err
}

// Replace stores a request only if no other request won since previous was
// read. Losing that race is not an error: the winner's email is on its way.
func (r *ManagementPasswordResetRepository) Replace(ctx context.Context, previous *models.ManagementPasswordReset, next models.ManagementPasswordReset) error {
	if previous == nil {
		_, err := r.collection().InsertOne(ctx, next)
		if mongo.IsDuplicateKeyError(err) {
			return nil
		}
		return err
	}
	_, err := r.collection().ReplaceOne(ctx, bson.M{"_id": previous.UserID, "requestedAt": previous.RequestedAt, "tokenHash": tokenHashFilter(previous.TokenHash)}, next)
	return err
}

func tokenHashFilter(hash string) interface{} {
	if hash == "" {
		return bson.M{"$exists": false}
	}
	return hash
}

// Complete changes the password, spends the link, signs out every session and
// queues the confirmation email in one transaction. Raising the MFA generation
// also rejects a session that an old-password sign-in is still creating; the
// second factor itself stays enabled.
func (r *ManagementPasswordResetRepository) Complete(ctx context.Context, reset models.ManagementPasswordReset, passwordHash, mailID, payload string, now time.Time) error {
	session, err := r.db.Client().StartSession()
	if err != nil {
		return err
	}
	defer session.EndSession(ctx)
	_, err = session.WithTransaction(ctx, func(tx mongo.SessionContext) (interface{}, error) {
		spent, err := r.collection().UpdateOne(tx, bson.M{"_id": reset.UserID, "tokenHash": reset.TokenHash, "expiresAt": bson.M{"$gt": now}}, bson.M{
			"$set":   bson.M{"mailId": mailID, "mailStatus": "queued", "encryptedPayload": payload, "attempts": 0, "nextAttemptAt": now, "purgeAt": now.Add(24 * time.Hour)},
			"$unset": bson.M{"tokenHash": "", "leaseKey": "", "leaseUntil": ""},
		})
		if err != nil {
			return nil, err
		}
		if spent.MatchedCount != 1 {
			return nil, ErrPasswordResetInvalid
		}
		filter := ManagementEmailLookup(reset.NormalizedEmail)
		filter["_id"], filter["isActive"], filter["accountVersion"] = reset.UserID, true, reset.AccountVersion
		if reset.AccountVersion == 0 {
			filter["accountVersion"] = bson.M{"$in": bson.A{int64(0), nil}}
		}
		changed, err := r.db.Collection("users").UpdateOne(tx, filter, bson.M{
			"$set": bson.M{"password": passwordHash, "updatedAt": now},
			// The link proves control of the mailbox; keep an earlier proof's date.
			"$min": bson.M{"emailVerifiedAt": now},
			"$inc": bson.M{"accountVersion": int64(1), "mfa.version": int64(1), "mfa.revision": int64(1)},
		})
		if err != nil {
			return nil, err
		}
		if changed.MatchedCount != 1 {
			return nil, ErrPasswordResetInvalid
		}
		_, err = r.db.Collection("auth_sessions").UpdateMany(tx, bson.M{"userId": reset.UserID.Hex(), "identity": bson.M{"$ne": "application"}, "revokedAt": bson.M{"$exists": false}}, bson.M{"$set": bson.M{"revokedAt": now, "updatedAt": now}})
		return nil, err
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()).SetWriteConcern(writeconcern.Majority()))
	return err
}

func (r *ManagementPasswordResetRepository) LeaseMail(ctx context.Context, worker string, now time.Time) (*models.ManagementPasswordReset, error) {
	var reset models.ManagementPasswordReset
	err := r.collection().FindOneAndUpdate(ctx, bson.M{"$or": bson.A{
		bson.M{"mailStatus": "queued", "nextAttemptAt": bson.M{"$lte": now}},
		bson.M{"mailStatus": "leased", "leaseUntil": bson.M{"$lte": now}},
	}}, bson.M{
		"$set": bson.M{"mailStatus": "leased", "leaseKey": worker + ":" + primitive.NewObjectID().Hex(), "leaseUntil": now.Add(time.Minute)},
		"$inc": bson.M{"attempts": 1},
	}, options.FindOneAndUpdate().SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}}).SetReturnDocument(options.After)).Decode(&reset)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return &reset, err
}

// FinishMail records "sent" or "failed", or requeues when status is "queued".
// A newer request has its own lease, so a late result cannot overwrite it.
func (r *ManagementPasswordResetRepository) FinishMail(ctx context.Context, reset models.ManagementPasswordReset, status string, next time.Time) error {
	unset := bson.M{"leaseKey": "", "leaseUntil": ""}
	if status != "queued" {
		unset["encryptedPayload"] = ""
	}
	_, err := r.collection().UpdateOne(ctx, bson.M{"_id": reset.UserID, "mailStatus": "leased", "leaseKey": reset.LeaseKey}, bson.M{"$set": bson.M{"mailStatus": status, "nextAttemptAt": next}, "$unset": unset})
	return err
}
