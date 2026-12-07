package repositories

import (
	"context"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

func (r *ProjectDomainRepository) PrepareProjectDomainDeletion(ctx context.Context, scope models.DomainScope, now time.Time) error {
	return r.withDomainTransaction(ctx, scope, func(sc mongo.SessionContext) error {
		// This is the same project write guard Reserve contends on. Once marked,
		// no new claim can be inserted while generic project deletion proceeds.
		if _, err := r.db.Collection("projects").UpdateOne(sc, bson.M{"_id": scope.ProjectID, "tenantId": scope.TenantID}, bson.M{"$set": bson.M{"isActive": false, "domainDeletionPending": true, "updatedAt": now}, "$unset": bson.M{"primaryDomainId": ""}, "$inc": bson.M{"domainVersion": 1}}); err != nil {
			return err
		}
		cur, err := r.db.Collection("project_domains").Find(sc, domainFilter(scope))
		if err != nil {
			return err
		}
		defer cur.Close(sc)
		var domains []models.ProjectDomain
		if err = cur.All(sc, &domains); err != nil {
			return err
		}
		for _, d := range domains {
			if d.Status == "removing" {
				continue
			}
			// Imported infrastructure cannot lose its old operation evidence via
			// generic deletion while its authority is still being migrated.
			if d.Imported {
				n, e := r.db.Collection("project_domain_authorities").CountDocuments(sc, bson.M{"_id": d.DeploymentTargetID, "mode": "native"})
				if e != nil {
					return e
				}
				if n != 1 {
					return ErrDomainBusy
				}
			}
			d.Status = "removing"
			d.Version++
			d.NextCheckAt = nil
			d.UpdatedAt = now
			quarantined := d.OperationState == "quarantined" || d.OperationState == "reconciling"
			if !quarantined {
				d.OperationState = "queued"
			}
			if _, err = r.db.Collection("project_domains").ReplaceOne(sc, bson.M{"_id": d.ID}, d); err != nil {
				return err
			}
			if _, err = r.db.Collection("project_domain_jobs").UpdateMany(sc, bson.M{"domainId": d.ID, "status": "queued"}, bson.M{"$set": bson.M{"status": "obsolete"}}); err != nil {
				return err
			}
			if !quarantined {
				if err = r.queueDomainJob(sc, d, "remove", now); err != nil {
					return err
				}
			}
			if err = r.domainAudit(sc, d, primitive.NilObjectID, "project_deletion_queued", now); err != nil {
				return err
			}
		}
		return nil
	})
}
