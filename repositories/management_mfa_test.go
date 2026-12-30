package repositories

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

func TestMFAStateUpdatesRequireRevisionAndActiveAccount(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("stale revision", func(mt *mtest.T) {
		repo := NewManagementMFARepository(mt.DB)
		id := primitive.NewObjectID()
		mt.AddMockResponses(mtest.CreateSuccessResponse(bson.E{Key: "n", Value: 0}, bson.E{Key: "nModified", Value: 0}))
		err := repo.CompareAndSwap(context.Background(), id, 7, models.ManagementMFAState{Revision: 8, Version: 2})
		if !errors.Is(err, models.ErrManagementMFAConflict) {
			mt.Fatalf("stale update = %v", err)
		}
		q := mt.GetStartedEvent().Command.Lookup("updates").Array().Index(0).Value().Document().Lookup("q").Document()
		if !q.Lookup("isActive").Boolean() || q.Lookup("_id").ObjectID() != id || q.Lookup("mfa.revision").Int64() != 7 {
			mt.Fatalf("unsafe CAS: %v", q)
		}
	})
}

func TestMFAAccountGenerationGuardsManagementSessions(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, tc := range []struct {
		name                       string
		version, sessionVersion    int64
		enabled, verified, allowed bool
	}{
		{"legacy account", 0, 0, false, false, true},
		{"enabled invalidates old session", 1, 0, true, false, false},
		{"password only denied", 1, 1, true, false, false},
		{"verified current session", 1, 1, true, true, true},
		{"disabled invalidates old session", 2, 1, false, true, false},
		{"disabled current unverified session", 2, 2, false, false, true},
		{"disabled current verified evidence denied", 2, 2, false, true, false},
	} {
		mt.Run(tc.name, func(mt *mtest.T) {
			id := primitive.NewObjectID()
			repo := NewAuthSessionRepositoryWithCollection(mt.Coll)
			mt.AddMockResponses(mtest.CreateCursorResponse(0, mt.DB.Name()+"."+mt.Coll.Name(), mtest.FirstBatch, bson.D{{Key: "userId", Value: id.Hex()}, {Key: "mfaVersion", Value: tc.sessionVersion}, {Key: "mfaVerified", Value: tc.verified}}), mtest.CreateCursorResponse(0, mt.DB.Name()+".users", mtest.FirstBatch, bson.D{{Key: "_id", Value: id}, {Key: "isActive", Value: true}, {Key: "mfa", Value: bson.M{"version": tc.version, "enabled": tc.enabled}}}))
			err := repo.ValidateManagementFamily(context.Background(), models.ManagementPrincipal{UserID: id.Hex(), TenantID: "tenant", FamilyID: "family", Scope: "tenant"}, time.Now())
			if tc.allowed && err != nil {
				mt.Fatal(err)
			}
			if !tc.allowed && !errors.Is(err, ErrManagementSessionInvalid) {
				mt.Fatalf("stale/insufficient evidence allowed: %v", err)
			}
		})
	}
}
