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

func jobScope(j models.DomainJob) models.DomainScope {
	return models.DomainScope{TenantID: j.TenantID, ProjectID: j.ProjectID}
}
func jobLeaseFilter(j models.DomainJob) bson.M {
	return bson.M{"_id": j.ID, "status": "leased", "leaseId": j.LeaseID}
}
func (r *ProjectDomainRepository) FinishJob(ctx context.Context, j models.DomainJob, status string) error {
	_, err := r.db.Collection("project_domain_jobs").UpdateOne(ctx, jobLeaseFilter(j), bson.M{"$set": bson.M{"status": status}})
	return err
}
func (r *ProjectDomainRepository) RetryJob(ctx context.Context, j models.DomainJob, due time.Time) error {
	_, err := r.db.Collection("project_domain_jobs").UpdateOne(ctx, jobLeaseFilter(j), bson.M{"$set": bson.M{"status": "queued", "dueAt": due}})
	return err
}
func (r *ProjectDomainRepository) PendingDomainOperations(ctx context.Context, id primitive.ObjectID) (int64, error) {
	return r.db.Collection("project_domain_operations").CountDocuments(ctx, bson.M{"domainId": id, "outcome": bson.M{"$in": bson.A{"dispatched", "ambiguous"}}})
}
func (r *ProjectDomainRepository) quarantineDomainJob(ctx context.Context, d models.ProjectDomain, j models.DomainJob, now time.Time) error {
	if _, err := r.db.Collection("project_domains").UpdateOne(ctx, bson.M{"_id": d.ID}, bson.M{"$set": bson.M{"operationState": "quarantined", "lastErrorCode": "provider_operation_ambiguous", "lastErrorMessage": "A provider operation needs support reconciliation", "nextCheckAt": nil, "updatedAt": now}}); err != nil {
		return err
	}
	if _, err := r.db.Collection("projects").UpdateOne(ctx, bson.M{"_id": d.ProjectID, "tenantId": d.TenantID, "primaryDomainId": d.ID}, bson.M{"$unset": bson.M{"primaryDomainId": ""}}); err != nil {
		return err
	}
	if err := r.FinishJob(ctx, j, "quarantined"); err != nil {
		return err
	}
	return r.domainAudit(ctx, d, primitive.NilObjectID, "quarantine", now)
}
func (r *ProjectDomainRepository) QuarantineJob(ctx context.Context, j models.DomainJob, now time.Time) error {
	return r.withDomainTransaction(ctx, jobScope(j), func(sc mongo.SessionContext) error {
		d, err := r.Get(sc, jobScope(j), j.DomainID)
		if err != nil {
			return err
		}
		if _, err = r.db.Collection("project_domain_operations").UpdateMany(sc, bson.M{"domainId": d.ID, "outcome": "dispatched"}, bson.M{"$set": bson.M{"outcome": "ambiguous"}}); err != nil {
			return err
		}
		return r.quarantineDomainJob(sc, *d, j, now)
	})
}
func (r *ProjectDomainRepository) MarkOperationAmbiguous(ctx context.Context, op models.DomainOperation, j models.DomainJob, now time.Time) error {
	if op.ID.IsZero() || op.DomainID != j.DomainID || op.JobID != j.ID || op.LeaseID != j.LeaseID || op.Version != j.Version || op.TenantID != j.TenantID || op.ProjectID != j.ProjectID {
		return ErrDomainVersion
	}
	return r.withDomainTransaction(ctx, jobScope(j), func(sc mongo.SessionContext) error {
		// Settlement and uncertainty contend on this exact attempt. A late report
		// cannot reopen a terminal operation or alter newer dispatched work.
		changed, err := r.db.Collection("project_domain_operations").UpdateOne(sc, bson.M{"_id": op.ID, "domainId": op.DomainID, "jobId": op.JobID, "leaseId": op.LeaseID, "version": op.Version, "targetId": op.TargetID, "outcome": "dispatched"}, bson.M{"$set": bson.M{"outcome": "ambiguous"}})
		if err != nil {
			return err
		}
		if changed.MatchedCount == 0 {
			return ErrDomainVersion
		}
		d, err := r.Get(sc, jobScope(j), op.DomainID)
		if err != nil {
			return err
		}
		if d.Hostname != op.Hostname || d.DeploymentTargetID != op.TargetID {
			return ErrDomainVersion
		}
		// A genuinely outstanding old mutation still fences a newer desired remove
		// generation; generation equality is deliberately not required here.
		return r.quarantineDomainJob(sc, *d, j, now)
	})
}
func (r *ProjectDomainRepository) ApplyOperationAcknowledgement(ctx context.Context, op models.DomainOperation, success bool, now time.Time) error {
	scope := models.DomainScope{TenantID: op.TenantID, ProjectID: op.ProjectID}
	return r.withDomainTransaction(ctx, scope, func(sc mongo.SessionContext) error {
		outcome := "rejected"
		if success {
			outcome = "succeeded"
		}
		result, err := r.db.Collection("project_domain_operations").UpdateOne(sc, bson.M{"_id": op.ID, "domainId": op.DomainID, "leaseId": op.LeaseID, "outcome": bson.M{"$in": bson.A{"dispatched", "ambiguous"}}}, bson.M{"$set": bson.M{"outcome": outcome, "acknowledgedAt": now}})
		if err != nil || result.MatchedCount == 0 {
			return err
		}
		d, err := r.Get(sc, scope, op.DomainID)
		if errors.Is(err, ErrDomainNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.Hostname != op.Hostname || d.DeploymentTargetID != op.TargetID {
			return ErrDomainVersion
		}
		set := bson.M{}
		if success && op.Kind == "attach" {
			set["attachmentProvenance"] = "created"
		}
		if d.Version == op.Version && d.OperationState != "quarantined" && d.OperationState != "reconciling" {
			set["operationState"] = "queued"
		}
		if len(set) > 0 {
			_, err = r.db.Collection("project_domains").UpdateOne(sc, bson.M{"_id": d.ID}, bson.M{"$set": set})
			if err != nil {
				return err
			}
		}
		return r.domainAudit(sc, *d, primitive.NilObjectID, "provider_"+op.Kind+"_"+outcome, now)
	})
}
func (r *ProjectDomainRepository) FinishCheck(ctx context.Context, in models.DomainCheckResult) error {
	return r.withDomainTransaction(ctx, jobScope(in.Job), func(sc mongo.SessionContext) error {
		d, err := r.Get(sc, jobScope(in.Job), in.Job.DomainID)
		if err != nil {
			return err
		}
		if d.Version != in.Job.Version || d.Status == "removing" {
			return ErrDomainVersion
		}
		if d.OperationState == "quarantined" || d.OperationState == "reconciling" {
			return ErrDomainQuarantined
		}
		f := jobLeaseFilter(in.Job)
		f["leaseUntil"] = bson.M{"$gt": in.Now}
		n, err := r.db.Collection("project_domain_jobs").CountDocuments(sc, f)
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrDomainVersion
		}
		// Keep last known positives for unavailable evidence, but a completed
		// adverse observation must take effect even if a later read failed.
		definiteNegative := false
		for _, observation := range []models.DomainObservation{in.State.Ownership, in.State.DNS, in.State.TLS, in.State.Routing} {
			if !observation.CheckedAt.IsZero() && (observation.Status == models.DomainPending || observation.Status == models.DomainError) {
				definiteNegative = true
			}
		}
		preserveActive := d.Status == "active" && in.FailureCode != "" && !definiteNegative
		if in.Ownership.Status == models.DomainReady && d.Ownership.Status != models.DomainReady {
			if !in.Now.Before(d.ReservationExpiresAt) || !in.Ownership.CheckedAt.Before(d.ReservationExpiresAt) {
				return ErrDomainBusy
			}
			d.Ownership = in.Ownership
		} else if d.Ownership.Status != models.DomainReady && in.Ownership.Status != "" {
			d.Ownership = in.Ownership
		}
		apply := func(destination *models.DomainObservation, observation models.DomainObservation) {
			if observation.Status != "" && observation.Status != models.DomainUnknown && !observation.CheckedAt.IsZero() {
				*destination = observation
			}
		}
		apply(&d.ProviderOwnership, in.State.Ownership)
		apply(&d.DNS, in.State.DNS)
		apply(&d.TLS, in.State.TLS)
		apply(&d.Routing, in.State.Routing)
		if in.State.DNSRecords != nil && (len(in.State.DNSRecords) > 0 || !in.State.DNS.CheckedAt.IsZero()) {
			d.DNSRecords = in.State.DNSRecords
		}

		d.LastCheckedAt = &in.Now
		d.UpdatedAt = in.Now
		d.OperationState = "idle"
		d.NextCheckAt = nil
		d.LastErrorCode = in.FailureCode
		d.LastErrorMessage = ""
		if in.CountAutomatic {
			d.AutoCheckCount++
		}
		d.Status = "pending"
		allReady := in.State.Attached && d.Ownership.Status == models.DomainReady && d.ProviderOwnership.Status == models.DomainReady && d.DNS.Status == models.DomainReady && d.TLS.Status == models.DomainReady && d.Routing.Status == models.DomainReady
		if preserveActive {
			d.Status = "active"
			d.LastErrorMessage = "Domain check is temporarily unavailable"
		} else if allReady && in.FailureCode == "" {
			projects, err := r.db.Collection("projects").CountDocuments(sc, bson.M{"_id": d.ProjectID, "tenantId": d.TenantID, "isActive": true, "initializing": bson.M{"$ne": true}, "domainDeletionPending": bson.M{"$ne": true}})
			if err != nil {
				return err
			}
			tenants, err := r.db.Collection("tenants").CountDocuments(sc, bson.M{"_id": d.TenantID, "isActive": true})
			if err != nil {
				return err
			}
			if projects == 1 && tenants == 1 {
				d.Status = "active"
				if d.VerifiedAt == nil {
					d.VerifiedAt = &in.Now
				}
			}
		} else if in.Permanent {
			d.Status = "failed"
			d.LastErrorMessage = "Domain provider setup needs attention"
		}
		if d.Status == "pending" && in.NextCheckAt != nil && in.NextCheckAt.Before(d.AutoCheckDeadline) && d.AutoCheckCount < in.Policy.MaxAutoChecks {
			d.NextCheckAt = in.NextCheckAt
			d.OperationState = "queued"
			if err = r.queueDomainJob(sc, *d, "check", *in.NextCheckAt); err != nil {
				return err
			}
		}
		if _, err = r.db.Collection("project_domains").ReplaceOne(sc, bson.M{"_id": d.ID, "version": d.Version}, d); err != nil {
			return err
		}
		if d.Status != "active" {
			if _, err = r.db.Collection("projects").UpdateOne(sc, bson.M{"_id": d.ProjectID, "tenantId": d.TenantID, "primaryDomainId": d.ID}, bson.M{"$unset": bson.M{"primaryDomainId": ""}}); err != nil {
				return err
			}
		}
		if err = r.FinishJob(sc, in.Job, "done"); err != nil {
			return err
		}
		action := "check_" + d.Status
		if in.FailureCode != "" {
			action = "check_error"
		}
		return r.domainAudit(sc, *d, primitive.NilObjectID, action, in.Now)
	})
}
func (r *ProjectDomainRepository) ExpireUnverifiedClaims(ctx context.Context, now time.Time) error {
	f := bson.M{"ownershipStatus.status": bson.M{"$ne": models.DomainReady}, "reservationExpiresAt": bson.M{"$lte": now}, "status": bson.M{"$ne": "removing"}, "imported": bson.M{"$ne": true}, "operationState": bson.M{"$nin": bson.A{"quarantined", "reconciling"}}}
	cur, err := r.db.Collection("project_domains").Find(ctx, f, options.Find().SetLimit(100))
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	var domains []models.ProjectDomain
	if err = cur.All(ctx, &domains); err != nil {
		return err
	}
	for _, candidate := range domains {
		scope := models.DomainScope{TenantID: candidate.TenantID, ProjectID: candidate.ProjectID}
		err = r.withDomainTransaction(ctx, scope, func(sc mongo.SessionContext) error {
			d, e := r.Get(sc, scope, candidate.ID)
			if e != nil {
				return e
			}
			if d.Ownership.Status == models.DomainReady || d.Status == "removing" || d.Imported || d.OperationState == "quarantined" || d.OperationState == "reconciling" || now.Before(d.ReservationExpiresAt) {
				return nil
			}
			d.Status = "removing"
			d.Version++
			d.OperationState = "queued"
			d.NextCheckAt = nil
			d.UpdatedAt = now
			if _, e = r.db.Collection("project_domains").ReplaceOne(sc, bson.M{"_id": d.ID}, d); e != nil {
				return e
			}
			if _, e = r.db.Collection("project_domain_jobs").UpdateMany(sc, bson.M{"domainId": d.ID, "status": "queued"}, bson.M{"$set": bson.M{"status": "obsolete"}}); e != nil {
				return e
			}
			if e = r.queueDomainJob(sc, *d, "remove", now); e != nil {
				return e
			}
			return r.domainAudit(sc, *d, primitive.NilObjectID, "reservation_expired", now)
		})
		if err != nil && !errors.Is(err, ErrDomainNotFound) {
			return err
		}
	}
	return nil
}
func (r *ProjectDomainRepository) ReleaseSettledClaim(ctx context.Context, j models.DomainJob, now time.Time) error {
	return r.withDomainTransaction(ctx, jobScope(j), func(sc mongo.SessionContext) error {
		d, err := r.Get(sc, jobScope(j), j.DomainID)
		if err != nil {
			return err
		}
		if d.Version != j.Version || d.Status != "removing" {
			return ErrDomainVersion
		}
		if d.OperationState == "quarantined" || d.OperationState == "reconciling" {
			return ErrDomainQuarantined
		}
		n, err := r.PendingDomainOperations(sc, d.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrDomainQuarantined
		}
		// Releasing a claim requires the currently leased removal worker. A
		// stale worker's successful HTTP acknowledgement is not that authority.
		n, err = r.db.Collection("project_domain_jobs").CountDocuments(sc, jobLeaseFilter(j))
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrDomainVersion
		}
		if err = r.domainAudit(sc, *d, primitive.NilObjectID, "released", now); err != nil {
			return err
		}
		if _, err = r.db.Collection("project_domains").DeleteOne(sc, bson.M{"_id": d.ID, "version": d.Version}); err != nil {
			return err
		}
		if _, err = r.db.Collection("projects").UpdateOne(sc, bson.M{"_id": d.ProjectID, "tenantId": d.TenantID, "primaryDomainId": d.ID}, bson.M{"$unset": bson.M{"primaryDomainId": ""}}); err != nil {
			return err
		}
		return r.FinishJob(sc, j, "done")
	})
}

func (r *ProjectDomainRepository) RecordRemovalFailure(ctx context.Context, j models.DomainJob, now, due time.Time, code string, terminal bool) error {
	return r.withDomainTransaction(ctx, jobScope(j), func(sc mongo.SessionContext) error {
		d, err := r.Get(sc, jobScope(j), j.DomainID)
		if err != nil {
			return err
		}
		if d.Version != j.Version || d.Status != "removing" {
			return ErrDomainVersion
		}
		if d.OperationState == "quarantined" || d.OperationState == "reconciling" {
			return ErrDomainQuarantined
		}
		n, err := r.db.Collection("project_domain_jobs").CountDocuments(sc, jobLeaseFilter(j))
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrDomainVersion
		}
		d.UpdatedAt = now
		d.LastErrorCode = code
		d.LastErrorMessage = "Domain removal will retry"
		d.OperationState = "queued"
		d.NextAttemptAt = &due
		status := "queued"
		if terminal {
			status = "failed"
			d.OperationState = "failed"
			d.NextAttemptAt = nil
			d.LastErrorMessage = "Domain removal needs attention; retry or contact support"
		}
		if _, err = r.db.Collection("project_domains").ReplaceOne(sc, bson.M{"_id": d.ID}, d); err != nil {
			return err
		}
		if _, err = r.db.Collection("project_domain_jobs").UpdateOne(sc, jobLeaseFilter(j), bson.M{"$set": bson.M{"status": status, "dueAt": due}}); err != nil {
			return err
		}
		return r.domainAudit(sc, *d, primitive.NilObjectID, "remove_"+status, now)
	})
}
