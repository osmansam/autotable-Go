package repositories

import (
	"context"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// Settlement is not activation. A new generation schedules normal provider
// reconciliation/cleanup only after every older operation is terminal.
func (r *ProjectDomainRepository) ResumeQuarantinedDomain(ctx context.Context, in models.DomainMutationInput, targetID string) error {
	return r.withDomainTransaction(ctx, in.Scope, func(sc mongo.SessionContext) error {
		d, err := r.Get(sc, in.Scope, in.DomainID)
		if err != nil {
			return err
		}
		if d.DeploymentTargetID != targetID || d.Imported || (d.OperationState != "quarantined" && d.OperationState != "reconciling") {
			return ErrDomainBusy
		}
		if _, err = r.LockDomainAuthority(sc, targetID, in.TargetBinding, "native"); err != nil {
			return err
		}
		if n, e := r.PendingDomainOperations(sc, d.ID); e != nil || n != 0 {
			return ErrDomainQuarantined
		}
		if n, e := r.PendingLegacyDomainOperations(sc, targetID); e != nil || n != 0 {
			return ErrDomainQuarantined
		}
		kind := "reconcile"
		if d.Status == "removing" || (d.Ownership.Status != models.DomainReady && !in.Now.Before(d.ReservationExpiresAt)) {
			d.Status = "removing"
			kind = "remove"
		} else {
			if err = r.guardProject(sc, in.Scope, true); err != nil {
				return err
			}
			d.Status = "pending"
		}
		d.Version++
		d.OperationState = "queued"
		d.UpdatedAt = in.Now
		d.LastErrorCode = ""
		d.LastErrorMessage = ""
		if _, err = r.db.Collection("project_domains").ReplaceOne(sc, domainFilterWithID(in.Scope, d.ID), d); err != nil {
			return err
		}
		if _, err = r.db.Collection("project_domain_jobs").UpdateMany(sc, bson.M{"domainId": d.ID, "status": bson.M{"$in": bson.A{"queued", "leased"}}}, bson.M{"$set": bson.M{"status": "obsolete"}}); err != nil {
			return err
		}
		if _, err = r.db.Collection("project_domain_jobs").InsertOne(sc, models.DomainJob{ID: primitive.NewObjectID(), DomainID: d.ID, TenantID: d.TenantID, ProjectID: d.ProjectID, Version: d.Version, Kind: kind, Status: "queued", DueAt: in.Now, Manual: true}); err != nil {
			return err
		}
		return r.domainAudit(sc, *d, primitive.NilObjectID, "operator_resume", in.Now)
	})
}
func domainFilterWithID(scope models.DomainScope, id primitive.ObjectID) bson.M {
	f := domainFilter(scope)
	f["_id"] = id
	return f
}
