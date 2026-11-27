package repositories

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func (r *ProjectDomainRepository) Reserve(ctx context.Context, in models.DomainReservationInput) (*models.ProjectDomain, error) {
	// BSON timestamps have millisecond precision. Return the exact persisted
	// deadline so consumers can compare it across requests without false drift.
	in.Now = in.Now.UTC().Truncate(time.Millisecond)
	if in.Hostname == "" || in.Hostname != strings.ToLower(in.Hostname) || in.TargetID == "" || (in.ActorID.IsZero() && strings.TrimSpace(in.Operator) == "") || in.Challenge.Value == "" || in.Now.IsZero() || in.Policy.ReservationLifetime <= 0 {
		return nil, ErrDomainBusy
	}
	obs := models.DomainObservation{Status: models.DomainPending}
	d := &models.ProjectDomain{ID: primitive.NewObjectID(), TenantID: in.Scope.TenantID, ProjectID: in.Scope.ProjectID, Hostname: in.Hostname, DeploymentTargetID: in.TargetID, Status: "pending", OperationState: "queued", Version: 1, Ownership: obs, ProviderOwnership: obs, DNS: obs, TLS: obs, Routing: obs, Challenge: in.Challenge, DNSRecords: []models.DomainDNSRecord{}, CreatedAt: in.Now, UpdatedAt: in.Now, AutoCheckDeadline: in.Now.Add(in.Policy.AutoCheckWindow), ReservationExpiresAt: in.Now.Add(in.Policy.ReservationLifetime)}
	d.Challenge.Type = "TXT"
	d.RecoveryID = in.RecoveryID
	d.Challenge.Name = "_autotable-verification." + d.Hostname
	err := r.withDomainTransaction(ctx, in.Scope, func(sc mongo.SessionContext) error {
		if _, err := r.LockDomainAuthority(sc, in.TargetID, in.TargetBinding, "native"); err != nil {
			return err
		}
		if err := r.guardProject(sc, in.Scope, true); err != nil {
			return err
		}
		if err := r.checkCapacity(sc, in); err != nil {
			return err
		}
		if err := r.requestWindow(sc, in.Scope, "create", in.Now, in.Policy.CreateProjectHour, in.Policy.CreateTenantHour); err != nil {
			return err
		}
		if _, err := r.db.Collection("project_domains").InsertOne(sc, d); err != nil {
			return err
		}
		if err := r.queueDomainJob(sc, *d, "connect", in.Now); err != nil {
			return err
		}
		return r.domainAudit(sc, *d, in.ActorID, "add", in.Now, in.Operator)
	})
	if mongo.IsDuplicateKeyError(err) {
		err = ErrDomainConflict
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}
func (r *ProjectDomainRepository) Get(ctx context.Context, scope models.DomainScope, id primitive.ObjectID) (*models.ProjectDomain, error) {
	f := domainFilter(scope)
	f["_id"] = id
	var d models.ProjectDomain
	if err := r.db.Collection("project_domains").FindOne(ctx, f).Decode(&d); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, ErrDomainNotFound
		}
		return nil, err
	}
	return &d, nil
}
func (r *ProjectDomainRepository) List(ctx context.Context, scope models.DomainScope, page, limit int) (models.DomainPage, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 100 {
		limit = 100
	}
	result := models.DomainPage{Items: []models.ProjectDomain{}, Page: page, Limit: limit}
	f := domainFilter(scope)
	n, err := r.db.Collection("project_domains").CountDocuments(ctx, f)
	if err != nil {
		return result, err
	}
	result.Total = n
	cur, err := r.db.Collection("project_domains").Find(ctx, f, options.Find().SetSort(bson.D{{Key: "hostname", Value: 1}}).SetSkip(int64(page-1)*int64(limit)).SetLimit(int64(limit)))
	if err != nil {
		return result, err
	}
	defer cur.Close(ctx)
	if err = cur.All(ctx, &result.Items); err != nil {
		return result, err
	}
	var p models.Project
	if err = r.db.Collection("projects").FindOne(ctx, bson.M{"_id": scope.ProjectID, "tenantId": scope.TenantID}).Decode(&p); err != nil {
		return result, err
	}
	for i := range result.Items {
		result.Items[i].IsPrimary = result.Items[i].ID == p.PrimaryDomainID && result.Items[i].Status == "active"
	}
	return result, nil
}
func (r *ProjectDomainRepository) domainAudit(ctx context.Context, d models.ProjectDomain, actor primitive.ObjectID, operation string, now time.Time, operator ...string) error {
	actorType := "management_user"
	if actor.IsZero() {
		actorType = "system"
	}
	event := bson.M{"_id": primitive.NewObjectID(), "tenantId": d.TenantID, "projectId": d.ProjectID, "domainId": d.ID, "actorId": actor, "actorType": actorType, "hostname": d.Hostname, "operation": operation, "at": now, "status": d.Status}
	if !d.RecoveryID.IsZero() {
		event["recoveryId"] = d.RecoveryID
	}
	if len(operator) > 0 && operator[0] != "" {
		event["actorType"] = "operator"
		event["operator"] = operator[0]
	}
	_, err := r.db.Collection("project_domain_events").InsertOne(ctx, event)
	return err
}
func (r *ProjectDomainRepository) mutate(ctx context.Context, in models.DomainMutationInput, kind string) (*models.ProjectDomain, error) {
	var result *models.ProjectDomain
	err := r.withDomainTransaction(ctx, in.Scope, func(sc mongo.SessionContext) error {
		d, err := r.Get(sc, in.Scope, in.DomainID)
		if err != nil {
			return err
		}
		if _, err = r.LockDomainAuthority(sc, d.DeploymentTargetID, in.TargetBinding, "native"); err != nil {
			return err
		}
		if in.ExpectedVersion != 0 && d.Version != in.ExpectedVersion {
			return ErrDomainVersion
		}
		if d.OperationState == "quarantined" || d.OperationState == "reconciling" {
			return ErrDomainQuarantined
		}
		if in.RecoveryOnly && (kind != "remove" || d.Imported || d.Ownership.Status == models.DomainReady || d.Status == "active" || in.Now.Before(d.ReservationExpiresAt)) {
			return ErrDomainConflict
		}
		if err = r.guardProject(sc, in.Scope, kind != "remove"); err != nil {
			return err
		}
		if kind == "primary" {
			if d.Status != "active" {
				return ErrDomainBusy
			}
			_, err = r.db.Collection("projects").UpdateOne(sc, bson.M{"_id": in.Scope.ProjectID, "tenantId": in.Scope.TenantID}, bson.M{"$set": bson.M{"primaryDomainId": d.ID}})
			if err != nil {
				return err
			}
			d.IsPrimary = true
			result = d
			return r.domainAudit(sc, *d, in.ActorID, kind, in.Now)
		}
		if kind == "verify" {
			if d.Status == "removing" {
				return ErrDomainBusy
			}
			if d.Ownership.Status != models.DomainReady && !in.Now.Before(d.ReservationExpiresAt) {
				return ErrDomainBusy
			}
			n, err := r.db.Collection("project_domain_jobs").CountDocuments(sc, bson.M{"domainId": d.ID, "status": bson.M{"$in": bson.A{"queued", "leased"}}})
			if err != nil {
				return err
			}
			if n > 0 {
				result = d
				return nil
			}
			var manual struct {
				LastManualCheckAt *time.Time `bson:"lastManualCheckAt"`
			}
			if err = r.db.Collection("project_domains").FindOne(sc, bson.M{"_id": d.ID}).Decode(&manual); err != nil {
				return err
			}
			if manual.LastManualCheckAt != nil && in.Now.Before(manual.LastManualCheckAt.Add(in.Policy.VerifyCooldown)) {
				return &DomainRateLimitError{RetryAfter: manual.LastManualCheckAt.Add(in.Policy.VerifyCooldown).Sub(in.Now)}
			}
			if err = r.requestWindow(sc, in.Scope, "verify", in.Now, in.Policy.VerifyProjectHour, in.Policy.VerifyTenantHour); err != nil {
				return err
			}
			if _, err = r.db.Collection("project_domains").UpdateOne(sc, bson.M{"_id": d.ID}, bson.M{"$set": bson.M{"lastManualCheckAt": in.Now, "operationState": "queued"}}); err != nil {
				return err
			}
			if err = r.queueDomainJob(sc, *d, "check", in.Now); err != nil {
				return err
			}
			if _, err = r.db.Collection("project_domain_jobs").UpdateMany(sc, bson.M{"domainId": d.ID, "status": "queued", "version": d.Version}, bson.M{"$set": bson.M{"manual": true}}); err != nil {
				return err
			}
		} else {
			if d.Status == "removing" {
				if d.OperationState == "failed" {
					if err = r.requestWindow(sc, in.Scope, "remove_retry", in.Now, in.Policy.VerifyProjectHour, in.Policy.VerifyTenantHour); err != nil {
						return err
					}
					d.OperationState = "queued"
					d.LastErrorCode = ""
					d.LastErrorMessage = ""
					d.NextAttemptAt = &in.Now
					d.UpdatedAt = in.Now
					if _, err = r.db.Collection("project_domains").ReplaceOne(sc, bson.M{"_id": d.ID}, d); err != nil {
						return err
					}
					if err = r.queueDomainJob(sc, *d, "remove", in.Now); err != nil {
						return err
					}
					if err = r.domainAudit(sc, *d, in.ActorID, "remove_retry", in.Now); err != nil {
						return err
					}
				}
				result = d
				return nil
			}
			// A removal changes the desired generation. Dispatched old operations
			// remain in the ledger and must settle before a detach or release.
			d.Version++
			d.Status = "removing"
			d.OperationState = "queued"
			d.UpdatedAt = in.Now
			d.NextCheckAt = nil
			d.NextAttemptAt = &in.Now
			d.LastErrorCode = ""
			d.LastErrorMessage = ""
			if _, err = r.db.Collection("project_domains").ReplaceOne(sc, bson.M{"_id": d.ID}, d); err != nil {
				return err
			}
			if _, err = r.db.Collection("projects").UpdateOne(sc, bson.M{"_id": in.Scope.ProjectID, "primaryDomainId": d.ID}, bson.M{"$unset": bson.M{"primaryDomainId": ""}}); err != nil {
				return err
			}
			if _, err = r.db.Collection("project_domain_jobs").UpdateMany(sc, bson.M{"domainId": d.ID, "status": "queued"}, bson.M{"$set": bson.M{"status": "obsolete"}}); err != nil {
				return err
			}
			if err = r.queueDomainJob(sc, *d, "remove", in.Now); err != nil {
				return err
			}
		}
		result = d
		return r.domainAudit(sc, *d, in.ActorID, kind, in.Now)
	})
	return result, err
}
func (r *ProjectDomainRepository) QueueVerification(ctx context.Context, in models.DomainMutationInput) (*models.ProjectDomain, error) {
	return r.mutate(ctx, in, "verify")
}
func (r *ProjectDomainRepository) SetPrimary(ctx context.Context, in models.DomainMutationInput) (*models.ProjectDomain, error) {
	return r.mutate(ctx, in, "primary")
}
func (r *ProjectDomainRepository) BeginRemoval(ctx context.Context, in models.DomainMutationInput) (*models.ProjectDomain, error) {
	return r.mutate(ctx, in, "remove")
}
