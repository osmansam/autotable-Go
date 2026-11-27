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
	"go.mongodb.org/mongo-driver/mongo/readpref"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
)

var (
	ErrDomainConflict    = errors.New("hostname is unavailable")
	ErrDomainQuota       = errors.New("domain allowance or unverified claim limit reached")
	ErrDomainNotFound    = errors.New("project domain not found")
	ErrDomainBusy        = errors.New("domain state does not allow this operation")
	ErrDomainVersion     = errors.New("domain state changed; refresh and retry")
	ErrDomainQuarantined = errors.New("domain provider operation requires reconciliation")
)

type DomainRateLimitError struct{ RetryAfter time.Duration }

func (e *DomainRateLimitError) Error() string { return "domain request limit exceeded" }

// Every mutation for a tenant contends on this guard. Counts and reservations
// then share a transaction snapshot; parallel projects cannot each spend the
// same remaining tenant slot. Initialize outside the transaction for Mongo 5.
func (r *ProjectDomainRepository) withDomainTransaction(ctx context.Context, scope models.DomainScope, fn func(mongo.SessionContext) error) error {
	if scope.TenantID.IsZero() || scope.ProjectID.IsZero() {
		return ErrDomainNotFound
	}
	_, err := r.db.Collection("project_domain_guards", options.Collection().SetWriteConcern(writeconcern.Majority())).UpdateOne(ctx, bson.M{"_id": scope.TenantID}, bson.M{"$setOnInsert": bson.M{"revision": int64(0)}}, options.Update().SetUpsert(true))
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return err
	}
	session, err := r.db.Client().StartSession()
	if err != nil {
		return err
	}
	defer session.EndSession(ctx)
	_, err = session.WithTransaction(ctx, func(sc mongo.SessionContext) (interface{}, error) {
		if _, err := r.db.Collection("project_domain_guards").UpdateOne(sc, bson.M{"_id": scope.TenantID}, bson.M{"$inc": bson.M{"revision": 1}}); err != nil {
			return nil, err
		}
		return nil, fn(sc)
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()).SetWriteConcern(writeconcern.Majority()).SetReadPreference(readpref.Primary()))
	return err
}
func (r *ProjectDomainRepository) guardProject(ctx context.Context, scope models.DomainScope, active bool) error {
	f := bson.M{"_id": scope.ProjectID, "tenantId": scope.TenantID, "domainDeletionPending": bson.M{"$ne": true}}
	if active {
		f["isActive"] = true
		f["initializing"] = bson.M{"$ne": true}
	}
	result, err := r.db.Collection("projects").UpdateOne(ctx, f, bson.M{"$inc": bson.M{"domainVersion": 1}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return ErrDomainNotFound
	}
	return nil
}
func (r *ProjectDomainRepository) requestWindow(ctx context.Context, scope models.DomainScope, kind string, now time.Time, projectLimit, tenantLimit int) error {
	if projectLimit <= 0 || tenantLimit <= 0 {
		return ErrDomainQuota
	}
	f := bson.M{"tenantId": scope.TenantID, "kind": kind, "at": bson.M{"$gt": now.Add(-time.Hour)}}
	total, err := r.db.Collection("project_domain_requests").CountDocuments(ctx, f)
	if err != nil {
		return err
	}
	f["projectId"] = scope.ProjectID
	project, err := r.db.Collection("project_domain_requests").CountDocuments(ctx, f)
	if err != nil {
		return err
	}
	if total >= int64(tenantLimit) || project >= int64(projectLimit) {
		return &DomainRateLimitError{RetryAfter: time.Hour}
	}
	_, err = r.db.Collection("project_domain_requests").InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "tenantId": scope.TenantID, "projectId": scope.ProjectID, "kind": kind, "at": now})
	return err
}
func (r *ProjectDomainRepository) checkCapacity(ctx context.Context, in models.DomainReservationInput) error {
	for _, tenantWide := range []bool{true, false} {
		f := bson.M{"tenantId": in.Scope.TenantID}
		totalLimit, unverifiedLimit := in.Allowance.TenantLimit, in.Policy.MaxUnverifiedTenant
		if !tenantWide {
			f["projectId"] = in.Scope.ProjectID
			totalLimit, unverifiedLimit = in.Allowance.ProjectLimit, in.Policy.MaxUnverifiedProject
			if totalLimit > models.MaxProjectDomainAliases {
				totalLimit = models.MaxProjectDomainAliases
			}
		}
		if totalLimit <= 0 || unverifiedLimit <= 0 {
			return ErrDomainQuota
		}
		n, err := r.db.Collection("project_domains").CountDocuments(ctx, f)
		if err != nil {
			return err
		}
		if n >= int64(totalLimit) {
			return ErrDomainQuota
		}
		f["ownershipStatus.status"] = bson.M{"$ne": models.DomainReady}
		n, err = r.db.Collection("project_domains").CountDocuments(ctx, f)
		if err != nil {
			return err
		}
		if n >= int64(unverifiedLimit) {
			return ErrDomainQuota
		}
	}
	return nil
}
