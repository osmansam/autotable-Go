package domainmigration

import (
	"context"
	"fmt"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"time"
)

func operatorIdentity(values []string, defaultOperator, defaultReason string) (string, string, error) {
	if len(values) == 0 {
		return defaultOperator, defaultReason, nil
	}
	if len(values) != 2 || !validOperator(values[0], values[1]) {
		return "", "", fmt.Errorf("operator identity and audit reason are required")
	}
	return values[0], values[1], nil
}
func LoadTarget(ctx context.Context, db *mongo.Database, id string) (models.DomainDeploymentTarget, error) {
	var row struct {
		Target models.DomainDeploymentTarget `bson:"target"`
	}
	if err := db.Collection("project_domain_migration_targets").FindOne(ctx, bson.M{"_id": id}).Decode(&row); err != nil {
		return row.Target, err
	}
	a, err := repositories.NewProjectDomainRepository(db).Authority(ctx, id)
	if err != nil {
		return row.Target, err
	}
	if row.Target.ID != id || models.DomainTargetBinding(row.Target) != a.BindingHash {
		return row.Target, repositories.ErrDomainAuthority
	}
	return row.Target, nil
}

type OperationStatus struct {
	ID         primitive.ObjectID `json:"id"`
	DomainID   primitive.ObjectID `json:"domainId,omitempty"`
	Generation int64              `json:"generation"`
	Kind       string             `json:"kind"`
	Outcome    string             `json:"outcome"`
	Hostname   string             `json:"hostname,omitempty"`
	Legacy     bool               `json:"legacy"`
}
type DomainOperatorStatus struct {
	Authority  models.DomainAuthority `json:"authority"`
	Domains    []models.ProjectDomain `json:"domains"`
	Operations []OperationStatus      `json:"operations"`
}

func Status(ctx context.Context, db *mongo.Database, id string) (DomainOperatorStatus, error) {
	result := DomainOperatorStatus{Domains: []models.ProjectDomain{}, Operations: []OperationStatus{}}
	r := repositories.NewProjectDomainRepository(db)
	a, err := r.Authority(ctx, id)
	if err != nil {
		return result, err
	}
	result.Authority = a
	cur, err := db.Collection("project_domains").Find(ctx, bson.M{"deploymentTargetId": id}, options.Find().SetSort(bson.D{{Key: "hostname", Value: 1}}).SetLimit(10001))
	if err != nil {
		return result, err
	}
	err = cur.All(ctx, &result.Domains)
	_ = cur.Close(ctx)
	if err != nil {
		return result, err
	}
	if len(result.Domains) > 10000 {
		return result, fmt.Errorf("operator domain inventory exceeds observation limit")
	}
	cur, err = db.Collection("project_domain_operations").Find(ctx, bson.M{"targetId": id}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(10001))
	if err != nil {
		return result, err
	}
	var native []models.DomainOperation
	err = cur.All(ctx, &native)
	_ = cur.Close(ctx)
	if err != nil {
		return result, err
	}
	if len(native) > 10000 {
		return result, fmt.Errorf("operator operation inventory exceeds observation limit")
	}
	for _, op := range native {
		result.Operations = append(result.Operations, OperationStatus{ID: op.ID, DomainID: op.DomainID, Generation: op.Version, Kind: op.Kind, Outcome: op.Outcome, Hostname: op.Hostname})
	}
	cur, err = db.Collection("project_domain_legacy_operations").Find(ctx, bson.M{"targetId": id}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(10001))
	if err != nil {
		return result, err
	}
	var legacy []models.DomainLegacyOperation
	err = cur.All(ctx, &legacy)
	_ = cur.Close(ctx)
	if err != nil {
		return result, err
	}
	if len(legacy) > 10000 {
		return result, fmt.Errorf("operator legacy-operation inventory exceeds observation limit")
	}
	for _, op := range legacy {
		result.Operations = append(result.Operations, OperationStatus{ID: op.ID, Generation: op.Generation, Kind: op.Method, Outcome: op.Outcome, Hostname: op.Hostname, Legacy: true})
	}
	return result, nil
}
func RenewMigrationChallenge(ctx context.Context, db *mongo.Database, target models.DomainDeploymentTarget, scope models.DomainScope, id primitive.ObjectID, policy models.DomainPolicy, operator, reason string) (*models.ProjectDomain, error) {
	if !validOperator(operator, reason) || !allowedTenant(target, scope.TenantID) || policy.ReservationLifetime <= 0 {
		return nil, repositories.ErrDomainConflict
	}
	r := repositories.NewProjectDomainRepository(db)
	var result *models.ProjectDomain
	err := repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		if _, err := r.LockDomainAuthority(sc, target.ID, models.DomainTargetBinding(target), "staged", "fenced"); err != nil {
			return err
		}
		if _, err := activeScope(sc, db, scope.TenantID, scope.ProjectID); err != nil {
			return err
		}
		d, err := r.Get(sc, scope, id)
		if err != nil {
			return err
		}
		if !d.Imported || d.DeploymentTargetID != target.ID || d.Status == "active" || d.Status == "removing" || d.OperationState == "quarantined" || d.Ownership.Status == models.DomainReady {
			return repositories.ErrDomainBusy
		}
		if n, err := r.PendingDomainOperations(sc, d.ID); err != nil || n != 0 {
			return repositories.ErrDomainQuarantined
		}
		d.Version++
		proof, err := services.NewDomainChallenge(scope, d.ID, d.Version)
		if err != nil {
			return err
		}
		proof.Name = "_autotable-verification." + d.Hostname
		d.Challenge = proof
		d.Ownership = models.DomainObservation{Status: models.DomainPending}
		d.Status = "pending"
		d.OperationState = "idle"
		d.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
		d.ReservationExpiresAt = d.UpdatedAt.Add(policy.ReservationLifetime)
		d.AutoCheckDeadline = d.UpdatedAt.Add(policy.AutoCheckWindow)
		d.ReconciledGeneration = 0
		if _, err = db.Collection("project_domains").ReplaceOne(sc, bson.M{"_id": id, "tenantId": scope.TenantID, "projectId": scope.ProjectID}, d); err != nil {
			return err
		}
		if _, err = db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": target.ID}, bson.M{"$set": bson.M{"finalGeneration": 0}}); err != nil {
			return err
		}
		result = d
		return audit(sc, db, target.ID, operator, reason, "renew_migration_challenge", bson.M{"domainId": id, "version": d.Version})
	})
	return result, err
}
func ExcludeRemovedImport(ctx context.Context, db *mongo.Database, target models.DomainDeploymentTarget, scope models.DomainScope, id primitive.ObjectID, provider services.DomainProvider, operator, reason string) error {
	if !validOperator(operator, reason) || provider == nil || !allowedTenant(target, scope.TenantID) {
		return repositories.ErrDomainConflict
	}
	r := repositories.NewProjectDomainRepository(db)
	a, err := r.Authority(ctx, target.ID)
	if err != nil {
		return err
	}
	if a.Mode != "fenced" || a.BindingHash != models.DomainTargetBinding(target) {
		return repositories.ErrDomainAuthority
	}
	d, err := r.Get(ctx, scope, id)
	if err != nil {
		return err
	}
	if !d.Imported || d.DeploymentTargetID != target.ID {
		return repositories.ErrDomainConflict
	}
	if n, e := r.PendingDomainOperations(ctx, d.ID); e != nil || n != 0 {
		return repositories.ErrDomainQuarantined
	}
	if n, e := r.PendingLegacyDomainOperations(ctx, target.ID); e != nil || n != 0 {
		return repositories.ErrDomainQuarantined
	}
	state, err := provider.Inspect(ctx, target, d.Hostname)
	if err != nil {
		return err
	}
	if state.Attached {
		return fmt.Errorf("provider attachment is still present; exclusion never detaches live infrastructure")
	}
	return repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		current, e := r.LockDomainAuthority(sc, target.ID, a.BindingHash, "fenced")
		if e != nil {
			return e
		}
		if current.Generation != a.Generation {
			return repositories.ErrDomainVersion
		}
		if n, e := r.PendingDomainOperations(sc, d.ID); e != nil || n != 0 {
			return repositories.ErrDomainQuarantined
		}
		if n, e := r.PendingLegacyDomainOperations(sc, target.ID); e != nil || n != 0 {
			return repositories.ErrDomainQuarantined
		}
		_, rows, _, conflicts, _, e := readSources(sc, db, authorityInput(current, target))
		if e != nil {
			return e
		}
		if len(conflicts) != 0 {
			return fmt.Errorf("legacy source is inconsistent")
		}
		for _, row := range rows {
			if row.RecordID == d.MigrationRecordID && (row.SchemaID != d.MigrationSourceID || row.Hostname != d.Hostname || row.LegacyStatus != "removing") {
				return fmt.Errorf("source is not explicitly retired or absent")
			}
		}
		key := target.ID + ":" + recordKey(d.TenantID, d.ProjectID, d.MigrationSourceID, d.MigrationRecordID)
		if _, e = db.Collection("project_domain_migration_exclusions").InsertOne(sc, bson.M{"_id": key, "targetId": target.ID, "tenantId": d.TenantID, "projectId": d.ProjectID, "schemaId": d.MigrationSourceID, "recordId": d.MigrationRecordID, "hostname": d.Hostname, "operator": operator, "reason": reason, "at": time.Now().UTC()}); e != nil {
			return e
		}
		result, e := db.Collection("project_domains").DeleteOne(sc, bson.M{"_id": d.ID, "tenantId": scope.TenantID, "projectId": scope.ProjectID, "version": d.Version, "imported": true})
		if e != nil {
			return e
		}
		if result.DeletedCount != 1 {
			return repositories.ErrDomainVersion
		}
		if _, e = db.Collection("projects").UpdateOne(sc, bson.M{"_id": d.ProjectID, "tenantId": d.TenantID, "primaryDomainId": d.ID}, bson.M{"$unset": bson.M{"primaryDomainId": ""}, "$inc": bson.M{"domainVersion": 1}}); e != nil {
			return e
		}
		if _, e = db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": target.ID}, bson.M{"$set": bson.M{"finalGeneration": 0}}); e != nil {
			return e
		}
		return audit(sc, db, target.ID, operator, reason, "exclude_removed_import", bson.M{"domainId": id, "hostname": d.Hostname})
	})
}
