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
)

func (r *ProjectDomainRepository) queueDomainJob(ctx context.Context, d models.ProjectDomain, kind string, due time.Time) error {
	_, err := r.db.Collection("project_domain_jobs").InsertOne(ctx, models.DomainJob{ID: primitive.NewObjectID(), DomainID: d.ID, TenantID: d.TenantID, ProjectID: d.ProjectID, Version: d.Version, Kind: kind, Status: "queued", DueAt: due})
	return err
}
func (r *ProjectDomainRepository) LeaseNext(ctx context.Context, workerID string, now time.Time) (*models.DomainJob, error) {
	if workerID == "" {
		return nil, ErrDomainBusy
	}
	f := bson.M{"$or": bson.A{bson.M{"status": "queued", "dueAt": bson.M{"$lte": now}}, bson.M{"status": "leased", "leaseUntil": bson.M{"$lte": now}}}}
	id := primitive.NewObjectID()
	until := now.Add(30 * time.Second)
	var prior models.DomainJob
	err := r.db.Collection("project_domain_jobs").FindOneAndUpdate(ctx, f, bson.M{"$set": bson.M{"status": "leased", "workerId": workerID, "leaseId": id, "leaseUntil": until}, "$inc": bson.M{"attempts": 1}}, options.FindOneAndUpdate().SetSort(bson.D{{Key: "dueAt", Value: 1}})).Decode(&prior)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	prior.Recovered = prior.Status == "leased"
	prior.Status = "leased"
	prior.WorkerID = workerID
	prior.LeaseID = id
	prior.LeaseUntil = until
	prior.Attempts++
	return &prior, nil
}
func (r *ProjectDomainRepository) RecordDispatch(ctx context.Context, in models.DomainOperationInput) (*models.DomainOperation, error) {
	var op *models.DomainOperation
	scope := models.DomainScope{TenantID: in.Job.TenantID, ProjectID: in.Job.ProjectID}
	current, err := r.Get(ctx, scope, in.Job.DomainID)
	if err != nil {
		return nil, err
	}
	if err = r.ensureProviderGuard(ctx, current.DeploymentTargetID); err != nil {
		return nil, err
	}
	err = r.withDomainTransaction(ctx, scope, func(sc mongo.SessionContext) error {
		d, err := r.Get(sc, scope, in.Job.DomainID)
		if err != nil {
			return err
		}
		if d.Version != in.Job.Version {
			return ErrDomainVersion
		}
		modes := []string{"native"}
		if in.Job.Kind == "migration_reconcile" && in.AuthorityGeneration > 0 {
			modes = []string{"fenced"}
		}
		authority, err := r.LockDomainAuthority(sc, d.DeploymentTargetID, in.TargetBinding, modes...)
		if err != nil {
			return err
		}
		if in.Job.Kind == "migration_reconcile" && (authority.Generation != in.AuthorityGeneration || authority.ReconcileRunID != in.AuthorityRunID || in.AuthorityRunID.IsZero() || !authority.CredentialsRetired || authority.ProviderRevocationReference == "" || authority.DeploymentDrainReference == "") {
			return ErrDomainAuthority
		}
		if n, e := r.PendingLegacyDomainOperations(sc, authority.ID); e != nil {
			return e
		} else if n != 0 {
			return ErrDomainQuarantined
		}
		// Non-destructive provider work requires a live destination at the
		// durable admission boundary. Writes serialize this with scope changes;
		// detach deliberately remains available from retained deletion evidence.
		if in.Kind != "detach" {
			if err = r.guardProject(sc, scope, true); err != nil {
				return err
			}
			tenant, e := r.db.Collection("tenants").UpdateOne(sc, bson.M{"_id": scope.TenantID, "isActive": true}, bson.M{"$inc": bson.M{"domainMutationVersion": 1}})
			if e != nil {
				return e
			}
			if tenant.MatchedCount != 1 {
				return ErrDomainNotFound
			}
		}
		if d.OperationState == "quarantined" || d.OperationState == "reconciling" {
			return ErrDomainQuarantined
		}
		n, err := r.db.Collection("project_domain_jobs").CountDocuments(sc, bson.M{"_id": in.Job.ID, "status": "leased", "leaseId": in.Job.LeaseID, "leaseUntil": bson.M{"$gt": in.Now}})
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrDomainVersion
		}
		n, err = r.db.Collection("project_domain_operations").CountDocuments(sc, bson.M{"domainId": d.ID, "outcome": bson.M{"$in": bson.A{"dispatched", "ambiguous"}}})
		if err != nil {
			return err
		}
		if n != 0 {
			return ErrDomainQuarantined
		}
		if err = r.lockProviderGuard(sc, d.DeploymentTargetID); err != nil {
			return err
		}
		limit := in.MaxConcurrent
		if limit <= 0 {
			limit = 4
		}
		n, err = r.db.Collection("project_domain_operations").CountDocuments(sc, bson.M{"targetId": d.DeploymentTargetID, "outcome": bson.M{"$in": bson.A{"dispatched", "ambiguous"}}})
		if err != nil {
			return err
		}
		if n >= int64(limit) {
			return &DomainRateLimitError{RetryAfter: time.Second}
		}
		op = &models.DomainOperation{ID: primitive.NewObjectID(), DomainID: d.ID, JobID: in.Job.ID, LeaseID: in.Job.LeaseID, TenantID: d.TenantID, ProjectID: d.ProjectID, Version: d.Version, TargetID: d.DeploymentTargetID, Hostname: d.Hostname, Kind: in.Kind, Outcome: "dispatched", DispatchedAt: in.Now}
		op.WorkerID = in.Job.WorkerID
		op.AuthorityGeneration = authority.Generation
		op.AuthorityRunID = authority.ReconcileRunID
		op.BindingHash = authority.BindingHash
		if _, err = r.db.Collection("project_domain_operations").InsertOne(sc, op); err != nil {
			return err
		}
		_, err = r.db.Collection("project_domains").UpdateOne(sc, bson.M{"_id": d.ID, "version": d.Version}, bson.M{"$set": bson.M{"operationState": "in_flight"}})
		return err
	})
	return op, err
}

// Slot contention and lease recovery are not provider attempts. Consume the
// bounded removal budget only immediately before starting provider work.
func (r *ProjectDomainRepository) BeginRemovalProviderAttempt(ctx context.Context, j models.DomainJob, now time.Time, limit int) (models.DomainJob, error) {
	f := jobLeaseFilter(j)
	f["kind"] = "remove"
	f["version"] = j.Version
	f["leaseUntil"] = bson.M{"$gt": now}
	f["$or"] = bson.A{bson.M{"providerAttempts": bson.M{"$lt": limit}}, bson.M{"providerAttempts": bson.M{"$exists": false}}}
	var current models.DomainJob
	err := r.db.Collection("project_domain_jobs").FindOneAndUpdate(ctx, f, bson.M{"$inc": bson.M{"providerAttempts": 1}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&current)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return current, ErrDomainVersion
	}
	return current, err
}
