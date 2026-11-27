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

type RecoveryInput struct {
	Destination                models.DomainScope
	Hostname, Operator, Reason string
}
type RecoveryChallenge struct {
	ID        primitive.ObjectID     `bson:"_id" json:"id"`
	Hostname  string                 `bson:"hostname" json:"hostname"`
	Challenge models.DomainDNSRecord `bson:"challenge" json:"challenge"`
	ExpiresAt time.Time              `bson:"expiresAt" json:"expiresAt"`
}
type recoveryRecord struct {
	RecoveryChallenge `bson:",inline"`
	TenantID          primitive.ObjectID `bson:"tenantId"`
	ProjectID         primitive.ObjectID `bson:"projectId"`
	TargetID          string             `bson:"targetId"`
	BindingHash       string             `bson:"bindingHash"`
	PriorDomainID     primitive.ObjectID `bson:"priorDomainId"`
	PriorVersion      int64              `bson:"priorVersion"`
	DomainID          primitive.ObjectID `bson:"domainId,omitempty"`
	State             string             `bson:"state"`
}
type RecoveryResult struct {
	State    string             `json:"state"`
	DomainID primitive.ObjectID `json:"domainId,omitempty"`
}

func recoverable(d models.ProjectDomain, now time.Time) bool {
	return !d.Imported && d.Status != "active" && d.Ownership.Status != models.DomainReady && d.OperationState != "quarantined" && d.OperationState != "reconciling" && !now.Before(d.ReservationExpiresAt)
}
func RequestRecoveryChallenge(ctx context.Context, db *mongo.Database, target models.DomainDeploymentTarget, input RecoveryInput) (RecoveryChallenge, error) {
	if !validOperator(input.Operator, input.Reason) {
		return RecoveryChallenge{}, fmt.Errorf("operator and audit reason are required")
	}
	host, err := services.NormalizeDomainHostname(input.Hostname, target.BaseDomains)
	if err != nil {
		return RecoveryChallenge{}, err
	}
	if !allowedTenant(target, input.Destination.TenantID) {
		return RecoveryChallenge{}, repositories.ErrDomainConflict
	}
	if _, err = activeScope(ctx, db, input.Destination.TenantID, input.Destination.ProjectID); err != nil {
		return RecoveryChallenge{}, err
	}
	r := repositories.NewProjectDomainRepository(db)
	if err = r.CheckDomainTarget(ctx, target, "native"); err != nil {
		return RecoveryChallenge{}, err
	}
	var prior models.ProjectDomain
	err = db.Collection("project_domains").FindOne(ctx, bson.M{"hostname": host}).Decode(&prior)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return RecoveryChallenge{}, err
	}
	if err == nil && !recoverable(prior, time.Now()) {
		return RecoveryChallenge{}, repositories.ErrDomainConflict
	}
	id := primitive.NewObjectID()
	proof, err := services.NewDomainChallenge(input.Destination, id, 1)
	if err != nil {
		return RecoveryChallenge{}, err
	}
	proof.Name = "_autotable-verification." + host
	public := RecoveryChallenge{ID: id, Hostname: host, Challenge: proof, ExpiresAt: time.Now().UTC().Add(time.Hour).Truncate(time.Millisecond)}
	record := recoveryRecord{RecoveryChallenge: public, TenantID: input.Destination.TenantID, ProjectID: input.Destination.ProjectID, TargetID: target.ID, BindingHash: models.DomainTargetBinding(target), PriorDomainID: prior.ID, PriorVersion: prior.Version, State: "issued"}
	err = repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		if _, e := r.LockDomainAuthority(sc, target.ID, record.BindingHash, "native"); e != nil {
			return e
		}
		if _, e := db.Collection("project_domain_recoveries").InsertOne(sc, record); e != nil {
			return e
		}
		return audit(sc, db, target.ID, input.Operator, input.Reason, "recovery_challenge", bson.M{"recoveryId": id, "hostname": host, "tenantId": input.Destination.TenantID, "projectId": input.Destination.ProjectID})
	})
	return public, err
}
func Recover(ctx context.Context, db *mongo.Database, target models.DomainDeploymentTarget, policy models.DomainPolicy, id primitive.ObjectID, dns services.DomainTXTResolver, operator, reason string) (RecoveryResult, error) {
	if !validOperator(operator, reason) || dns == nil {
		return RecoveryResult{}, fmt.Errorf("operator, audit reason and DNS observation are required")
	}
	var recovery recoveryRecord
	if err := db.Collection("project_domain_recoveries").FindOne(ctx, bson.M{"_id": id, "targetId": target.ID, "bindingHash": models.DomainTargetBinding(target)}).Decode(&recovery); err != nil {
		return RecoveryResult{}, repositories.ErrDomainConflict
	}
	scope := models.DomainScope{TenantID: recovery.TenantID, ProjectID: recovery.ProjectID}
	if !allowedTenant(target, scope.TenantID) {
		return RecoveryResult{}, repositories.ErrDomainConflict
	}
	if _, err := activeScope(ctx, db, scope.TenantID, scope.ProjectID); err != nil {
		return RecoveryResult{}, err
	}
	r := repositories.NewProjectDomainRepository(db)
	if err := r.CheckDomainTarget(ctx, target, "native"); err != nil {
		return RecoveryResult{}, err
	}
	var current models.ProjectDomain
	err := db.Collection("project_domains").FindOne(ctx, bson.M{"hostname": recovery.Hostname}).Decode(&current)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return RecoveryResult{}, err
	}
	if err == nil && current.RecoveryID == id && current.TenantID == scope.TenantID && current.ProjectID == scope.ProjectID {
		return RecoveryResult{State: "queued", DomainID: current.ID}, nil
	}
	if !time.Now().Before(recovery.ExpiresAt) || recovery.State == "queued" {
		return RecoveryResult{}, repositories.ErrDomainConflict
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	values, proofErr := dns.LookupTXT(lookup, recovery.Challenge.Name)
	cancel()
	proven := false
	if proofErr == nil {
		for _, value := range values {
			proven = proven || value == recovery.Challenge.Value
		}
	}
	if !proven {
		return RecoveryResult{}, fmt.Errorf("fresh ownership proof is required")
	}
	if err == nil {
		if current.ID != recovery.PriorDomainID || !recoverable(current, time.Now()) {
			return RecoveryResult{}, repositories.ErrDomainConflict
		}
		if current.Status != "removing" {
			if e := repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
				if _, e := r.LockDomainAuthority(sc, target.ID, recovery.BindingHash, "native"); e != nil {
					return e
				}
				if _, e := db.Collection("project_domain_recoveries").UpdateOne(sc, bson.M{"_id": id}, bson.M{"$set": bson.M{"proofVerifiedAt": time.Now().UTC()}}); e != nil {
					return e
				}
				return audit(sc, db, target.ID, operator, reason, "recovery_cleanup_requested", bson.M{"recoveryId": id, "priorDomainId": current.ID})
			}); e != nil {
				return RecoveryResult{}, e
			}
			_, err = r.BeginRemoval(ctx, models.DomainMutationInput{Scope: models.DomainScope{TenantID: current.TenantID, ProjectID: current.ProjectID}, DomainID: current.ID, ActorID: primitive.NilObjectID, ExpectedVersion: recovery.PriorVersion, Now: time.Now().UTC(), Policy: policy, TargetBinding: recovery.BindingHash, RecoveryOnly: true})
			if err != nil {
				return RecoveryResult{}, err
			}
		}
		return RecoveryResult{State: "cleanup_pending"}, nil
	}
	// Normal reservation applies the current allowance, abuse limits, global
	// uniqueness and initial worker lifecycle. The fresh recovery nonce remains
	// bound to this destination and is checked again by the new claim's worker.
	allowance, err := (services.ConfiguredDomainAllowance{Policy: policy}).Allowance(ctx, scope)
	if err != nil {
		return RecoveryResult{}, err
	}
	d, err := r.Reserve(ctx, models.DomainReservationInput{Scope: scope, Hostname: recovery.Hostname, TargetID: target.ID, TargetBinding: recovery.BindingHash, RecoveryID: recovery.ID, Operator: operator, Now: time.Now().UTC(), Policy: policy, Allowance: allowance, Challenge: recovery.Challenge})
	if err != nil {
		return RecoveryResult{}, err
	}
	if _, err = db.Collection("project_domain_recoveries").UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"state": "queued", "domainId": d.ID, "proofVerifiedAt": time.Now().UTC()}}); err != nil {
		return RecoveryResult{}, err
	}
	if err = audit(ctx, db, target.ID, operator, reason, "recovery_reserved", bson.M{"recoveryId": id, "domainId": d.ID, "tenantId": d.TenantID, "projectId": d.ProjectID}); err != nil {
		return RecoveryResult{}, err
	}
	return RecoveryResult{State: "queued", DomainID: d.ID}, nil
}

type TerminalOperation struct {
	ID         primitive.ObjectID `json:"id"`
	Generation int64              `json:"generation"`
	Kind       string             `json:"kind"`
	Outcome    string             `json:"outcome"`
}
type TerminalEvidence struct {
	Operator   string              `json:"operator"`
	Reason     string              `json:"reason"`
	Kind       string              `json:"kind"`
	Reference  string              `json:"reference"`
	Legacy     bool                `json:"legacy"`
	DomainID   primitive.ObjectID  `json:"domainId"`
	Operations []TerminalOperation `json:"operations"`
}

func ResolveTerminalEvidence(ctx context.Context, db *mongo.Database, targetID string, evidence TerminalEvidence) error {
	if !validOperator(evidence.Operator, evidence.Reason) || evidence.Kind != "provider-terminal" || evidence.Reference == "" || len(evidence.Reference) > 2000 || len(evidence.Operations) == 0 || (!evidence.Legacy && evidence.DomainID.IsZero()) {
		return fmt.Errorf("exact provider-terminal operation evidence is required; DNS, 404 snapshots and elapsed leases are insufficient")
	}
	r := repositories.NewProjectDomainRepository(db)
	return repositories.DomainAuthorityTransaction(ctx, db, func(sc mongo.SessionContext) error {
		if _, err := r.LockDomainAuthority(sc, targetID, "", "staged", "draining", "fenced", "native"); err != nil {
			return err
		}
		seen := map[primitive.ObjectID]bool{}
		for _, entry := range evidence.Operations {
			if entry.ID.IsZero() || seen[entry.ID] || entry.Generation <= 0 || (entry.Outcome != "applied" && entry.Outcome != "not_applied" && entry.Outcome != "cancelled") {
				return repositories.ErrDomainConflict
			}
			seen[entry.ID] = true
			name := "project_domain_operations"
			if evidence.Legacy {
				name = "project_domain_legacy_operations"
			}
			filter := bson.M{"_id": entry.ID, "targetId": targetID}
			if evidence.Legacy {
				filter["generation"] = entry.Generation
				filter["method"] = entry.Kind
			} else {
				filter["version"] = entry.Generation
				filter["kind"] = entry.Kind
				filter["domainId"] = evidence.DomainID
			}
			var row struct {
				Outcome  string `bson:"outcome"`
				Hostname string `bson:"hostname"`
			}
			if err := db.Collection(name).FindOne(sc, filter).Decode(&row); err != nil {
				return repositories.ErrDomainConflict
			}
			outcome := "operator_" + entry.Outcome
			if row.Outcome == outcome {
				continue
			}
			if row.Outcome != "dispatched" && row.Outcome != "ambiguous" {
				return repositories.ErrDomainBusy
			}
			if !evidence.Legacy {
				if err := db.Collection("project_domains").FindOne(sc, bson.M{"_id": evidence.DomainID, "deploymentTargetId": targetID, "hostname": row.Hostname}).Err(); err != nil {
					return repositories.ErrDomainConflict
				}
			}
			if _, err := db.Collection(name).UpdateOne(sc, filter, bson.M{"$set": bson.M{"outcome": outcome, "terminalEvidence": evidence.Reference, "settledAt": time.Now().UTC()}}); err != nil {
				return err
			}
			if !evidence.Legacy && entry.Kind == "attach" && entry.Outcome == "applied" {
				if _, err := db.Collection("project_domains").UpdateOne(sc, bson.M{"_id": evidence.DomainID, "deploymentTargetId": targetID}, bson.M{"$set": bson.M{"attachmentProvenance": "created"}}); err != nil {
					return err
				}
			}
		}
		if _, err := db.Collection("project_domain_authorities").UpdateOne(sc, bson.M{"_id": targetID}, bson.M{"$set": bson.M{"finalGeneration": 0}}); err != nil {
			return err
		}
		return audit(sc, db, targetID, evidence.Operator, evidence.Reason, "terminal_operation_evidence", evidence)
	})
}
func ResumeQuarantined(ctx context.Context, db *mongo.Database, target models.DomainDeploymentTarget, tenantID, projectID, domainID primitive.ObjectID, operator, reason string) error {
	if !validOperator(operator, reason) || !allowedTenant(target, tenantID) {
		return repositories.ErrDomainConflict
	}
	r := repositories.NewProjectDomainRepository(db)
	if err := r.ResumeQuarantinedDomain(ctx, models.DomainMutationInput{Scope: models.DomainScope{TenantID: tenantID, ProjectID: projectID}, DomainID: domainID, Now: time.Now().UTC(), Policy: models.DefaultDomainPolicy(), TargetBinding: models.DomainTargetBinding(target)}, target.ID); err != nil {
		return err
	}
	return audit(ctx, db, target.ID, operator, reason, "resume_quarantine_reconciliation", bson.M{"domainId": domainID, "tenantId": tenantID, "projectId": projectID})
}
