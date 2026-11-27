package domainmigration

import (
	"context"
	"errors"
	"fmt"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"time"
)

func freshOwnership(ctx context.Context, dns services.DomainTXTResolver, d models.ProjectDomain, now time.Time) models.DomainObservation {
	obs := models.DomainObservation{Status: models.DomainPending, CheckedAt: now, Source: "autotable.dns-txt"}
	// A previously proven claim may retain ownership; an unproven migration
	// challenge cannot first become valid after its original reservation ends.
	if d.Ownership.Status != models.DomainReady && !now.Before(d.ReservationExpiresAt) {
		obs.ErrorCode = "migration_challenge_expired"
		return obs
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	values, err := dns.LookupTXT(lookup, d.Challenge.Name)
	obs.CheckedAt = time.Now().UTC()
	if d.Ownership.Status != models.DomainReady && !obs.CheckedAt.Before(d.ReservationExpiresAt) {
		obs.ErrorCode = "migration_challenge_expired"
		return obs
	}
	if err == nil {
		for _, value := range values {
			if value == d.Challenge.Value && value != "" {
				obs.Status = models.DomainReady
				break
			}
		}
	}
	return obs
}
func migrationMutation(ctx context.Context, r *repositories.ProjectDomainRepository, a models.DomainAuthority, target models.DomainDeploymentTarget, d models.ProjectDomain, kind string, call func() error) error {
	now := time.Now().UTC().Truncate(time.Millisecond)
	j := models.DomainJob{ID: primitive.NewObjectID(), DomainID: d.ID, TenantID: d.TenantID, ProjectID: d.ProjectID, Version: d.Version, Kind: "migration_reconcile", Status: "leased", WorkerID: "migration-operator", LeaseID: primitive.NewObjectID(), LeaseUntil: now.Add(30 * time.Second), DueAt: now, Manual: true}
	err := repositories.DomainAuthorityTransaction(ctx, r.Database(), func(sc mongo.SessionContext) error {
		current, e := r.LockDomainAuthority(sc, a.ID, models.DomainTargetBinding(target), "fenced")
		if e != nil {
			return e
		}
		if current.Generation != a.Generation || current.ReconcileRunID != a.ReconcileRunID || !current.CredentialsRetired {
			return repositories.ErrDomainAuthority
		}
		if n, e := r.PendingLegacyDomainOperations(sc, a.ID); e != nil || n != 0 {
			return repositories.ErrDomainQuarantined
		}
		_, e = r.Database().Collection("project_domain_jobs").InsertOne(sc, j)
		return e
	})
	if err != nil {
		return err
	}
	op, err := r.RecordDispatch(ctx, models.DomainOperationInput{Job: j, Kind: kind, Now: now, TargetBinding: models.DomainTargetBinding(target), AuthorityGeneration: a.Generation, AuthorityRunID: a.ReconcileRunID})
	if err != nil {
		return err
	}
	err = call()
	ack, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err != nil {
		var providerError *services.DomainProviderError
		if !errors.As(err, &providerError) || providerError.Ambiguous {
			if e := r.MarkOperationAmbiguous(ack, *op, j, time.Now().UTC()); e != nil {
				return e
			}
			return repositories.ErrDomainQuarantined
		}
		if e := r.ApplyOperationAcknowledgement(ack, *op, false, time.Now().UTC()); e != nil {
			return e
		}
		_ = r.FinishJob(ack, j, "failed")
		return err
	}
	if err = r.ApplyOperationAcknowledgement(ack, *op, true, time.Now().UTC()); err != nil {
		return err
	}
	return r.FinishJob(ack, j, "done")
}
func quarantineImportedTarget(ctx context.Context, db *mongo.Database, targetID string) error {
	return repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		if _, err := db.Collection("project_domains").UpdateMany(sc, bson.M{"deploymentTargetId": targetID, "imported": true}, bson.M{"$set": bson.M{"operationState": "quarantined", "status": "pending", "lastErrorCode": "legacy_operation_unsettled"}}); err != nil {
			return err
		}
		_, err := db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": targetID}, bson.M{"$set": bson.M{"finalGeneration": 0}})
		return err
	})
}
func Reconcile(ctx context.Context, db *mongo.Database, target models.DomainDeploymentTarget, provider services.DomainProvider, dns services.DomainTXTResolver, repair bool, identity ...string) error {
	operator, reason, identityErr := operatorIdentity(identity, "system", "Observe staged domain ownership and provider readiness")
	if identityErr != nil {
		return identityErr
	}
	if provider == nil || dns == nil {
		return fmt.Errorf("provider and DNS observation are required")
	}
	r := repositories.NewProjectDomainRepository(db)
	a, err := r.Authority(ctx, target.ID)
	if err != nil {
		return err
	}
	if a.BindingHash != models.DomainTargetBinding(target) || (a.Mode != "staged" && a.Mode != "fenced") || (repair && a.Mode != "fenced") {
		return repositories.ErrDomainAuthority
	}
	if a.Mode == "fenced" {
		if n, e := r.PendingLegacyDomainOperations(ctx, a.ID); e != nil {
			return e
		} else if n != 0 {
			if e = quarantineImportedTarget(ctx, db, a.ID); e != nil {
				return e
			}
			return repositories.ErrDomainQuarantined
		}
	}
	runID := primitive.NewObjectID()
	err = repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		current, e := r.LockDomainAuthority(sc, a.ID, a.BindingHash, a.Mode)
		if e != nil {
			return e
		}
		if current.Generation != a.Generation {
			return repositories.ErrDomainVersion
		}
		if a.Mode == "fenced" {
			if n, e := r.PendingLegacyDomainOperations(sc, a.ID); e != nil || n != 0 {
				return repositories.ErrDomainQuarantined
			}
			if n, e := db.Collection("project_domain_operations").CountDocuments(sc, bson.M{"targetId": a.ID, "outcome": bson.M{"$in": bson.A{"dispatched", "ambiguous"}}}); e != nil || n != 0 {
				return repositories.ErrDomainQuarantined
			}
		}
		_, e = db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": a.ID}, bson.M{"$set": bson.M{"reconcileRunId": runID, "finalGeneration": 0, "finalReconciledAt": nil}})
		return e
	})
	if err != nil {
		return err
	}
	a.ReconcileRunID = runID
	_, sourceRows, sourceHash, conflicts, _, err := readSources(ctx, db, authorityInput(a, target))
	if err != nil {
		return err
	}
	if len(conflicts) != 0 {
		return fmt.Errorf("legacy source is inconsistent; review a new preflight")
	}
	byRecord := map[string]MigrationDomain{}
	for _, row := range sourceRows {
		byRecord[recordKey(row.TenantID, row.ProjectID, row.SchemaID, row.RecordID)] = row
	}
	cur, err := db.Collection("project_domains").Find(ctx, bson.M{"deploymentTargetId": target.ID, "imported": true})
	if err != nil {
		return err
	}
	var domains []models.ProjectDomain
	err = cur.All(ctx, &domains)
	_ = cur.Close(ctx)
	if err != nil {
		return err
	}
	if len(domains) != len(sourceRows) {
		return fmt.Errorf("legacy source records changed; stage new records or explicitly resolve removals")
	}
	versions := map[string]int64{}
	for _, d := range domains {
		row, exists := byRecord[recordKey(d.TenantID, d.ProjectID, d.MigrationSourceID, d.MigrationRecordID)]
		if !exists || row.Hostname != d.Hostname || row.SchemaID != d.MigrationSourceID || row.TenantID != d.TenantID || row.ProjectID != d.ProjectID || row.LegacyStatus == "removing" {
			return fmt.Errorf("legacy source intent changed; refusing to restore an absent or removing source")
		}
		if n, e := r.PendingDomainOperations(ctx, d.ID); e != nil || n != 0 {
			return repositories.ErrDomainQuarantined
		}
		if _, err = activeScope(ctx, db, d.TenantID, d.ProjectID); err != nil {
			return err
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		ownership := freshOwnership(ctx, dns, d, now)
		state, e := provider.Inspect(ctx, target, d.Hostname)
		if e != nil {
			return e
		}
		if repair && ownership.Status == models.DomainReady && !state.Attached {
			if err = migrationMutation(ctx, r, a, target, d, "attach", func() error { _, e := provider.Attach(ctx, target, d.Hostname); return e }); err != nil {
				return err
			}
			state, err = provider.Inspect(ctx, target, d.Hostname)
			if err != nil {
				return err
			}
		}
		if repair && ownership.Status == models.DomainReady && state.Attached && state.Ownership.Status != models.DomainReady {
			if err = migrationMutation(ctx, r, a, target, d, "verify", func() error { _, e := provider.Verify(ctx, target, d.Hostname); return e }); err != nil {
				return err
			}
			state, err = provider.Inspect(ctx, target, d.Hostname)
			if err != nil {
				return err
			}
		}
		now = time.Now().UTC().Truncate(time.Millisecond)
		err = repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
			current, e := r.LockDomainAuthority(sc, a.ID, a.BindingHash, a.Mode)
			if e != nil {
				return e
			}
			if current.Generation != a.Generation || current.ReconcileRunID != a.ReconcileRunID {
				return repositories.ErrDomainVersion
			}
			if a.Mode == "fenced" {
				if n, e := r.PendingLegacyDomainOperations(sc, a.ID); e != nil || n != 0 {
					return repositories.ErrDomainQuarantined
				}
			}
			if n, e := r.PendingDomainOperations(sc, d.ID); e != nil || n != 0 {
				return repositories.ErrDomainQuarantined
			}
			set := bson.M{"ownershipStatus": ownership, "providerOwnershipStatus": state.Ownership, "dnsStatus": state.DNS, "tlsStatus": state.TLS, "routingStatus": state.Routing, "dnsRecords": state.DNSRecords, "lastCheckedAt": now, "updatedAt": now, "status": "pending", "operationState": "idle", "migrationPrimary": row.IsPrimary, "reconciledGeneration": int64(0)}
			if !state.Attached {
				set["routingStatus"] = models.DomainObservation{Status: models.DomainPending, CheckedAt: now, Source: "provider.attachment"}
			}
			if state.Attached && ownership.Status == models.DomainReady && d.AttachmentProvenance != "created" {
				set["attachmentProvenance"] = "adopted"
			}
			if a.Mode == "fenced" {
				set["reconciledGeneration"] = a.Generation
			}
			result, e := db.Collection("project_domains").UpdateOne(sc, bson.M{"_id": d.ID, "version": d.Version, "status": bson.M{"$ne": "removing"}}, bson.M{"$set": set, "$inc": bson.M{"version": 1}})
			if e != nil {
				return e
			}
			if result.MatchedCount != 1 {
				return repositories.ErrDomainVersion
			}
			_, e = db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": a.ID}, bson.M{"$set": bson.M{"finalGeneration": 0}})
			return e
		})
		if err != nil {
			return err
		}
		versions[d.ID.Hex()] = d.Version + 1
	}
	if a.Mode == "staged" {
		return audit(ctx, db, target.ID, operator, reason, "staging_reconcile", bson.M{"claims": len(versions), "sourceHash": sourceHash})
	}
	return repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		current, e := r.LockDomainAuthority(sc, a.ID, a.BindingHash, "fenced")
		if e != nil {
			return e
		}
		if current.Generation != a.Generation || current.ReconcileRunID != a.ReconcileRunID {
			return repositories.ErrDomainVersion
		}
		_, _, hash, conflicts, _, e := readSources(sc, db, authorityInput(a, target))
		if e != nil {
			return e
		}
		if hash != sourceHash || len(conflicts) != 0 {
			return fmt.Errorf("legacy source changed during reconciliation")
		}
		if n, e := r.PendingLegacyDomainOperations(sc, a.ID); e != nil || n != 0 {
			return repositories.ErrDomainQuarantined
		}
		for id, version := range versions {
			oid, _ := primitive.ObjectIDFromHex(id)
			if e := db.Collection("project_domains").FindOne(sc, bson.M{"_id": oid, "version": version, "reconciledGeneration": a.Generation}).Err(); e != nil {
				return repositories.ErrDomainVersion
			}
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		_, e = db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": a.ID}, bson.M{"$set": bson.M{"finalGeneration": a.Generation, "finalDomainVersions": versions, "finalSourceHash": sourceHash, "finalReconciledAt": now}})
		if e != nil {
			return e
		}
		return audit(sc, db, target.ID, operator, reason, "post_fence_reconcile", bson.M{"generation": a.Generation, "claims": len(versions), "sourceHash": sourceHash, "repair": repair})
	})
}
