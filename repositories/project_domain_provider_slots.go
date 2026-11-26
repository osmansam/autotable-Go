package repositories

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
)

func (r *ProjectDomainRepository) ensureProviderGuard(ctx context.Context, target string) error {
	_, err := r.db.Collection("project_domain_provider_guards", options.Collection().SetWriteConcern(writeconcern.Majority())).UpdateOne(ctx, bson.M{"_id": target}, bson.M{"$setOnInsert": bson.M{"revision": int64(0)}}, options.Update().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		return nil
	}
	return err
}
func (r *ProjectDomainRepository) lockProviderGuard(ctx context.Context, target string) error {
	_, err := r.db.Collection("project_domain_provider_guards").UpdateOne(ctx, bson.M{"_id": target}, bson.M{"$inc": bson.M{"revision": 1}})
	return err
}
func (r *ProjectDomainRepository) AcquireProviderSlot(ctx context.Context, j models.DomainJob, target string, limit int, now time.Time) (*models.DomainProviderSlot, error) {
	if limit <= 0 || limit > 100 {
		return nil, ErrDomainBusy
	}
	if err := r.ensureProviderGuard(ctx, target); err != nil {
		return nil, err
	}
	var acquired *models.DomainProviderSlot
	err := r.withDomainTransaction(ctx, jobScope(j), func(sc mongo.SessionContext) error {
		if err := r.lockProviderGuard(sc, target); err != nil {
			return err
		}
		for i := 0; i < limit; i++ {
			id := fmt.Sprintf("%s/%d", target, i)
			var existing models.DomainProviderSlot
			err := r.db.Collection("project_domain_provider_slots").FindOne(sc, bson.M{"_id": id}).Decode(&existing)
			if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
				return err
			}
			if err == nil {
				if existing.LeaseUntil.After(now) {
					continue
				}
				n, err := r.PendingDomainOperations(sc, existing.DomainID)
				if err != nil {
					return err
				}
				if n > 0 {
					continue
				}
			}
			slot := models.DomainProviderSlot{ID: id, DomainID: j.DomainID, LeaseID: primitive.NewObjectID(), LeaseUntil: now.Add(30 * time.Second)}
			if _, err = r.db.Collection("project_domain_provider_slots").ReplaceOne(sc, bson.M{"_id": id}, slot, options.Replace().SetUpsert(true)); err != nil {
				return err
			}
			acquired = &slot
			return nil
		}
		return &DomainRateLimitError{RetryAfter: time.Second}
	})
	return acquired, err
}
func (r *ProjectDomainRepository) RenewProviderLease(ctx context.Context, j models.DomainJob, slot models.DomainProviderSlot, now time.Time) error {
	f := jobLeaseFilter(j)
	f["leaseUntil"] = bson.M{"$gt": now}
	result, err := r.db.Collection("project_domain_jobs").UpdateOne(ctx, f, bson.M{"$set": bson.M{"leaseUntil": now.Add(30 * time.Second)}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return ErrDomainVersion
	}
	result, err = r.db.Collection("project_domain_provider_slots").UpdateOne(ctx, bson.M{"_id": slot.ID, "leaseId": slot.LeaseID, "leaseUntil": bson.M{"$gt": now}}, bson.M{"$set": bson.M{"leaseUntil": now.Add(30 * time.Second)}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return ErrDomainVersion
	}
	return nil
}
func (r *ProjectDomainRepository) ReleaseProviderSlot(ctx context.Context, slot models.DomainProviderSlot) error {
	n, err := r.PendingDomainOperations(ctx, slot.DomainID)
	if err != nil {
		return err
	}
	if n > 0 {
		return ErrDomainQuarantined
	}
	_, err = r.db.Collection("project_domain_provider_slots").DeleteOne(ctx, bson.M{"_id": slot.ID, "leaseId": slot.LeaseID})
	return err
}
