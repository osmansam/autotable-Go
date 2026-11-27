package domainmigration

import (
	"context"
	"errors"
	"fmt"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
	"time"
)

func audit(ctx context.Context, db *mongo.Database, target, operator, reason, action string, details interface{}) error {
	_, err := db.Collection("project_domain_operator_events", options.Collection().SetWriteConcern(writeconcern.Majority())).InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "targetId": target, "operator": operator, "reason": reason, "operation": action, "details": details, "at": time.Now().UTC()})
	return err
}
func Stage(ctx context.Context, db *mongo.Database, report MigrationReport, identity ...string) error {
	operator, reason, identityErr := operatorIdentity(identity, report.Input.Operator, report.Input.Reason)
	if identityErr != nil {
		return identityErr
	}
	if report.Hash == "" || len(report.Conflicts) != 0 {
		return fmt.Errorf("a conflict-free reviewed preflight report is required")
	}
	policy, err := configs.LoadProjectDomainPolicy()
	if err != nil {
		return err
	}
	current, err := Preflight(ctx, db, report.Input)
	if err != nil {
		return err
	}
	if len(current.Conflicts) != 0 || current.Hash != report.Hash || digest(report) != digest(current) {
		return fmt.Errorf("preflight changed; review a fresh report")
	}
	r := repositories.NewProjectDomainRepository(db)
	if err = r.EnsureIndexes(ctx); err != nil {
		return err
	}
	return repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		_, sourceRows, sourceHash, conflicts, _, e := readSources(sc, db, current.Input)
		if e != nil {
			return e
		}
		if sourceHash != current.SourceHash || len(conflicts) != 0 || digest(sourceRows) != digest(current.Domains) {
			return fmt.Errorf("source changed while staging")
		}
		a, e := r.Authority(sc, report.Input.Target.ID)
		if errors.Is(e, mongo.ErrNoDocuments) {
			a = models.DomainAuthority{ID: report.Input.Target.ID, BindingHash: models.DomainTargetBinding(report.Input.Target), ProviderTargetKey: report.Input.Target.Provider + ":" + report.Input.Target.ProjectID, Mode: "staged", Generation: 1, Sources: report.Input.Sources, CredentialIDs: report.Input.CredentialIDs, StagedAt: time.Now().UTC()}
			if _, e = db.Collection("project_domain_authorities").InsertOne(sc, a); e != nil {
				return e
			}
		} else if e != nil {
			return e
		} else {
			if a.BindingHash != models.DomainTargetBinding(report.Input.Target) || a.Mode != "staged" || digest(a.Sources) != digest(report.Input.Sources) || digest(a.CredentialIDs) != digest(report.Input.CredentialIDs) {
				return fmt.Errorf("staging cannot replace a target or legacy authority inventory")
			}
			if _, e = r.LockDomainAuthority(sc, a.ID, a.BindingHash, "staged"); e != nil {
				return e
			}
		}
		if _, e = db.Collection("project_domain_migration_targets").UpdateOne(sc, bson.M{"_id": a.ID}, bson.M{"$setOnInsert": bson.M{"target": report.Input.Target}}, options.Update().SetUpsert(true)); e != nil {
			return e
		}
		for _, source := range a.Sources {
			var existing struct {
				TargetID string `bson:"targetId"`
			}
			e = db.Collection("project_domain_legacy_sources").FindOne(sc, bson.M{"_id": sourceKey(source)}).Decode(&existing)
			if e == nil && existing.TargetID != a.ID {
				return fmt.Errorf("source already belongs to another authority")
			}
			if e != nil && !errors.Is(e, mongo.ErrNoDocuments) {
				return e
			}
			if errors.Is(e, mongo.ErrNoDocuments) {
				if _, e = db.Collection("project_domain_legacy_sources").InsertOne(sc, bson.M{"_id": sourceKey(source), "targetId": a.ID}); e != nil {
					return e
				}
			}
		}
		for _, id := range a.CredentialIDs {
			var existing struct {
				TargetID string `bson:"targetId"`
			}
			e = db.Collection("project_domain_retired_credentials").FindOne(sc, bson.M{"_id": id}).Decode(&existing)
			if e == nil && existing.TargetID != "" && existing.TargetID != a.ID {
				return fmt.Errorf("credential is already bound to another authority")
			}
			if e != nil && !errors.Is(e, mongo.ErrNoDocuments) {
				return e
			}
			if errors.Is(e, mongo.ErrNoDocuments) {
				if _, e = db.Collection("project_domain_retired_credentials").InsertOne(sc, bson.M{"_id": id, "targetId": a.ID, "mode": "staged"}); e != nil {
					return e
				}
			} else if existing.TargetID == "" {
				if _, e = db.Collection("project_domain_retired_credentials").UpdateOne(sc, bson.M{"_id": id, "targetId": "", "mode": "unbound"}, bson.M{"$set": bson.M{"targetId": a.ID, "mode": "staged"}, "$inc": bson.M{"revision": 1}}); e != nil {
					return e
				}
			}
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		obs := models.DomainObservation{Status: models.DomainPending}
		projectCounts := map[models.DomainScope]int64{}
		for _, source := range sourceRows {
			scope := models.DomainScope{TenantID: source.TenantID, ProjectID: source.ProjectID}
			if _, seen := projectCounts[scope]; !seen {
				guarded, e := db.Collection("projects").UpdateOne(sc, bson.M{"_id": scope.ProjectID, "tenantId": scope.TenantID, "isActive": true, "initializing": bson.M{"$ne": true}, "domainDeletionPending": bson.M{"$ne": true}}, bson.M{"$inc": bson.M{"domainVersion": 1}})
				if e != nil {
					return e
				}
				if guarded.MatchedCount != 1 {
					return repositories.ErrDomainNotFound
				}
				count, e := db.Collection("project_domains").CountDocuments(sc, bson.M{"tenantId": scope.TenantID, "projectId": scope.ProjectID})
				if e != nil {
					return e
				}
				projectCounts[scope] = count
			}
			var d models.ProjectDomain
			e = db.Collection("project_domains").FindOne(sc, bson.M{"hostname": source.Hostname}).Decode(&d)
			if e == nil {
				if !d.Imported || d.DeploymentTargetID != a.ID || d.TenantID != source.TenantID || d.ProjectID != source.ProjectID || d.MigrationSourceID != source.SchemaID || d.MigrationRecordID != source.RecordID {
					return repositories.ErrDomainConflict
				}
				continue
			}
			if !errors.Is(e, mongo.ErrNoDocuments) {
				return e
			}
			if projectCounts[scope] >= models.MaxProjectDomainAliases {
				return repositories.ErrDomainQuota
			}
			id := primitive.NewObjectID()
			challenge, e := services.NewDomainChallenge(scope, id, 1)
			if e != nil {
				return e
			}
			challenge.Name = "_autotable-verification." + source.Hostname
			d = models.ProjectDomain{ID: id, TenantID: scope.TenantID, ProjectID: scope.ProjectID, Hostname: source.Hostname, DeploymentTargetID: a.ID, Status: "pending", OperationState: "idle", Version: 1, Ownership: obs, ProviderOwnership: obs, DNS: obs, TLS: obs, Routing: obs, Challenge: challenge, DNSRecords: []models.DomainDNSRecord{}, CreatedAt: now, UpdatedAt: now, AutoCheckDeadline: now.Add(policy.AutoCheckWindow), ReservationExpiresAt: now.Add(policy.ReservationLifetime), Imported: true, MigrationSourceID: source.SchemaID, MigrationRecordID: source.RecordID, MigrationPrimary: source.IsPrimary}
			if _, e = db.Collection("project_domains").InsertOne(sc, d); e != nil {
				return e
			}
			projectCounts[scope]++
		}
		return audit(sc, db, a.ID, operator, reason, "stage", bson.M{"reportHash": report.Hash, "sourceHash": report.SourceHash})
	})
}

type RetirementEvidence struct {
	Operator                    string `json:"operator"`
	Reason                      string `json:"reason"`
	ImpactHash                  string `json:"impactHash"`
	ProviderRevocationReference string `json:"providerRevocationReference"`
	DeploymentDrainReference    string `json:"deploymentDrainReference"`
	OtherWorkloadsSeparated     bool   `json:"otherWorkloadsSeparated"`
}

// Fence closes new admission before retiring database grants. It cannot settle
// older HTTP requests; those remain in the operation ledger independently.
func Fence(ctx context.Context, db *mongo.Database, targetID string, evidence RetirementEvidence) error {
	if !validOperator(evidence.Operator, evidence.Reason) || evidence.ImpactHash == "" || evidence.ProviderRevocationReference == "" || evidence.DeploymentDrainReference == "" || !evidence.OtherWorkloadsSeparated {
		return fmt.Errorf("reviewed credential impact, upstream token retirement, worker-drain evidence and workload separation are required")
	}
	r := repositories.NewProjectDomainRepository(db)
	a, err := r.Authority(ctx, targetID)
	if err != nil {
		return err
	}
	impact, err := CredentialImpact(ctx, db, targetID)
	if err != nil {
		return err
	}
	if impact.Hash != evidence.ImpactHash {
		return fmt.Errorf("credential impact changed; review a fresh impact report")
	}
	if a.Mode != "staged" && a.Mode != "draining" && a.Mode != "fenced" {
		return repositories.ErrDomainAuthority
	}
	// Admission closes in its own majority transaction. If later credential or
	// job checks fail, mode stays draining and both authorities stay disabled.
	if a.Mode == "staged" || a.Mode == "fenced" {
		err = repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
			if _, e := r.LockDomainAuthority(sc, targetID, a.BindingHash, a.Mode); e != nil {
				return e
			}
			_, e := db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": targetID}, bson.M{"$set": bson.M{"mode": "draining", "finalGeneration": 0}, "$inc": bson.M{"generation": 1}})
			return e
		})
		if err != nil {
			return err
		}
	}
	return repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		current, e := r.LockDomainAuthority(sc, targetID, a.BindingHash, "draining", "fenced")
		if e != nil {
			return e
		}
		core, e := credentialCore(sc, db, current.CredentialIDs)
		if e != nil {
			return e
		}
		if core != impact.CoreHash {
			return fmt.Errorf("credential grants or secrets changed while fencing; review a fresh impact report")
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		for _, id := range current.CredentialIDs {
			// Grant creation also contends on this retirement row, preventing
			// a pre-revocation snapshot from inserting a late new grant.
			if _, e = db.Collection("project_domain_retired_credentials").UpdateOne(sc, bson.M{"_id": id, "targetId": targetID}, bson.M{"$set": bson.M{"mode": "retired"}, "$inc": bson.M{"revision": 1}}); e != nil {
				return e
			}
			if _, e = db.Collection("external_api_credentials").UpdateOne(sc, bson.M{"_id": id}, bson.M{"$set": bson.M{"revokedAt": now, "updatedAt": now}}); e != nil {
				return e
			}
			if _, e = db.Collection("external_api_credential_grants").DeleteMany(sc, bson.M{"credentialId": id}); e != nil {
				return e
			}
		}

		cur, e := db.Collection("dynamic_outbox").Find(sc, bson.M{"operation": bson.M{"$in": bson.A{models.DynamicOutboxOperationWorkflowStep, models.DynamicOutboxOperationCronWorkflow}}, "$or": bson.A{bson.M{"status": bson.M{"$nin": bson.A{"done", "domain_fenced"}}}, bson.M{"status": "done", "attempts": bson.M{"$gt": 0}}}}, options.Find().SetBatchSize(500))
		if e != nil {
			return e
		}
		defer cur.Close(sc)
		for cur.Next(sc) {
			var job models.DynamicOutboxEvent
			if e = cur.Decode(&job); e != nil {
				return e
			}
			if !legacyOutboxBelongsToAuthority(job, current) {
				continue
			}
			if job.Status == "processing" || job.Attempts > 0 || job.Status == "failed" {
				t, _ := primitive.ObjectIDFromHex(job.TenantID)
				p, _ := primitive.ObjectIDFromHex(job.ProjectID)
				host, _ := job.Payload.Record["hostname"].(string)
				op := models.DomainLegacyOperation{ID: job.ID, TargetID: targetID, Generation: current.Generation, TenantID: t, ProjectID: p, OutboxEventID: job.ID, Hostname: host, Method: "LEGACY_OUTBOX", Outcome: "ambiguous", DispatchedAt: job.UpdatedAt.Time()}
				if _, e = db.Collection("project_domain_legacy_operations").UpdateOne(sc, bson.M{"_id": op.ID}, bson.M{"$setOnInsert": op}, options.Update().SetUpsert(true)); e != nil {
					return e
				}
			}
			if _, e = db.Collection("dynamic_outbox").UpdateOne(sc, bson.M{"_id": job.ID}, bson.M{"$set": bson.M{"status": "domain_fenced", "lastError": "Legacy domain authority retired", "updatedAt": primitive.NewDateTimeFromTime(now)}, "$unset": bson.M{"expireAt": ""}}); e != nil {
				return e
			}
		}
		if e = cur.Err(); e != nil {
			return e
		}

		if _, e = db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": targetID}, bson.M{"$set": bson.M{"mode": "fenced", "fencedAt": now, "credentialsRetired": true, "providerRevocationReference": evidence.ProviderRevocationReference, "deploymentDrainReference": evidence.DeploymentDrainReference, "finalGeneration": 0, "finalReconciledAt": nil}}); e != nil {
			return e
		}
		return audit(sc, db, targetID, evidence.Operator, evidence.Reason, "fence_and_retire_credentials", evidence)
	})
}

func authorityInput(a models.DomainAuthority, target models.DomainDeploymentTarget) MigrationInput {
	return MigrationInput{Target: target, Sources: a.Sources, CredentialIDs: a.CredentialIDs}
}
func ready(d models.ProjectDomain) bool {
	return d.Ownership.Status == models.DomainReady && d.ProviderOwnership.Status == models.DomainReady && d.DNS.Status == models.DomainReady && d.TLS.Status == models.DomainReady && d.Routing.Status == models.DomainReady && (d.AttachmentProvenance == "adopted" || d.AttachmentProvenance == "created") && d.OperationState != "quarantined" && d.OperationState != "reconciling" && d.Status != "removing"
}

// Cutover rechecks the exact fenced generation, source rows and every observed
// claim version in the same transaction which enables native routing/writes.
func Cutover(ctx context.Context, db *mongo.Database, targetID string, identity ...string) error {
	operator, reason, err := operatorIdentity(identity, "system", "Activate reviewed fenced native domain authority")
	if err != nil {
		return err
	}
	r := repositories.NewProjectDomainRepository(db)
	return repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		a, err := r.LockDomainAuthority(sc, targetID, "", "fenced")
		if err != nil {
			return err
		}
		if !a.CredentialsRetired || a.ProviderRevocationReference == "" || a.DeploymentDrainReference == "" || a.FinalGeneration != a.Generation || a.FinalReconciledAt == nil || a.FencedAt == nil || a.FinalReconciledAt.Before(*a.FencedAt) {
			return fmt.Errorf("fresh post-fence reconciliation and credential/drain evidence are required")
		}
		if time.Since(*a.FinalReconciledAt) > 5*time.Minute {
			return fmt.Errorf("final reconciliation is older than five minutes; observe it again")
		}
		if n, e := r.PendingLegacyDomainOperations(sc, targetID); e != nil || n != 0 {
			return repositories.ErrDomainQuarantined
		}
		if n, e := db.Collection("project_domain_operations").CountDocuments(sc, bson.M{"targetId": targetID, "outcome": bson.M{"$in": bson.A{"dispatched", "ambiguous"}}}); e != nil || n != 0 {
			return repositories.ErrDomainQuarantined
		}
		if n, e := db.Collection("external_api_credential_grants").CountDocuments(sc, bson.M{"credentialId": bson.M{"$in": a.CredentialIDs}}); e != nil || n != 0 {
			return fmt.Errorf("legacy provider credential still has workflow grants")
		}
		for _, id := range a.CredentialIDs {
			if e := db.Collection("external_api_credentials").FindOne(sc, bson.M{"_id": id, "revokedAt": bson.M{"$type": "date"}}).Err(); e != nil {
				return fmt.Errorf("legacy provider credential retirement changed")
			}
		}
		var snapshot struct {
			Target models.DomainDeploymentTarget `bson:"target"`
		}
		if err = db.Collection("project_domain_migration_targets").FindOne(sc, bson.M{"_id": targetID}).Decode(&snapshot); err != nil {
			return err
		}
		_, rows, hash, conflicts, _, err := readSources(sc, db, authorityInput(a, snapshot.Target))
		if err != nil {
			return err
		}
		if hash != a.FinalSourceHash || len(conflicts) != 0 {
			return fmt.Errorf("legacy source changed after final reconciliation")
		}
		cur, err := db.Collection("project_domains").Find(sc, bson.M{"deploymentTargetId": targetID})
		if err != nil {
			return err
		}
		var domains []models.ProjectDomain
		err = cur.All(sc, &domains)
		_ = cur.Close(sc)
		if err != nil {
			return err
		}
		if len(domains) != len(a.FinalDomainVersions) {
			return repositories.ErrDomainVersion
		}
		byRecord := map[string]MigrationDomain{}
		for _, row := range rows {
			byRecord[recordKey(row.TenantID, row.ProjectID, row.SchemaID, row.RecordID)] = row
		}
		primaries := map[primitive.ObjectID]primitive.ObjectID{}
		for _, d := range domains {
			if d.Version != a.FinalDomainVersions[d.ID.Hex()] || d.ReconciledGeneration != a.Generation || !ready(d) || d.LastCheckedAt == nil || d.LastCheckedAt.Before(*a.FencedAt) || time.Since(*d.LastCheckedAt) > 5*time.Minute {
				return fmt.Errorf("claim lacks current post-fence readiness")
			}
			if _, e := activeScope(sc, db, d.TenantID, d.ProjectID); e != nil {
				return e
			}
			if d.Imported {
				row, ok := byRecord[recordKey(d.TenantID, d.ProjectID, d.MigrationSourceID, d.MigrationRecordID)]
				if !ok || row.SchemaID != d.MigrationSourceID || row.Hostname != d.Hostname || row.LegacyStatus == "removing" {
					return fmt.Errorf("legacy source intent changed")
				}
			}
			if d.MigrationPrimary {
				if !primaries[d.ProjectID].IsZero() {
					return fmt.Errorf("competing primary intent")
				}
				primaries[d.ProjectID] = d.ID
			}
			if _, err = db.Collection("project_domains").UpdateOne(sc, bson.M{"_id": d.ID, "version": d.Version}, bson.M{"$set": bson.M{"status": "active", "operationState": "idle", "imported": false, "verifiedAt": *a.FinalReconciledAt, "updatedAt": time.Now().UTC()}}); err != nil {
				return err
			}
			if _, err = db.Collection("projects").UpdateOne(sc, bson.M{"_id": d.ProjectID, "tenantId": d.TenantID}, bson.M{"$inc": bson.M{"domainVersion": 1}}); err != nil {
				return err
			}
		}
		for project, primary := range primaries {
			if _, err = db.Collection("projects").UpdateOne(sc, bson.M{"_id": project}, bson.M{"$set": bson.M{"primaryDomainId": primary}}); err != nil {
				return err
			}
		}
		if _, err = db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": targetID, "generation": a.Generation}, bson.M{"$set": bson.M{"mode": "native"}}); err != nil {
			return err
		}
		return audit(sc, db, targetID, operator, reason, "cutover", bson.M{"generation": a.Generation, "claims": len(domains), "sourceHash": hash})
	})
}
