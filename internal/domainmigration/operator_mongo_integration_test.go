//go:build integration

package domainmigration

import (
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"testing"
	"time"
)

func TestDomainMigrationRenewedChallengeKeepsLegacyInfrastructureAndInvalidatesOldProof(t *testing.T) {
	f, in, _ := migrationFixture(t)
	d := stageFixture(t, f, in)
	_, _ = f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": d.ID}, bson.M{"$set": bson.M{"reservationExpiresAt": time.Now().Add(-time.Hour)}})
	fresh, err := RenewMigrationChallenge(f.Ctx, f.DB, in.Target, models.DomainScope{TenantID: d.TenantID, ProjectID: d.ProjectID}, d.ID, models.DefaultDomainPolicy(), in.Operator, "Renew expired staging proof")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Challenge.Value == d.Challenge.Value || fresh.ID != d.ID || fresh.Version <= d.Version {
		t.Fatal("migration challenge was reused or transferred")
	}
	p := &providerFixture{attached: true, tls: true}
	if err = Reconcile(f.Ctx, f.DB, in.Target, p, dnsFixture{d.Challenge.Name: {d.Challenge.Value}}, false); err != nil {
		t.Fatal(err)
	}
	got, _ := repositories.NewProjectDomainRepository(f.DB).Get(f.Ctx, models.DomainScope{TenantID: d.TenantID, ProjectID: d.ProjectID}, d.ID)
	if got.Ownership.Status == models.DomainReady || p.attaches != 0 || p.detaches != 0 {
		t.Fatal("renewal accepted old proof or changed legacy hosting")
	}
}
func TestDomainMigrationExplicitRemovedImportExclusionRequiresAbsentSettledProvider(t *testing.T) {
	f, in, record := migrationFixture(t)
	d := stageFixture(t, f, in)
	fenceFixture(t, f, in)
	_, _ = f.DB.Collection(utils.GetProjectCollectionName(d.TenantID.Hex(), d.ProjectID.Hex(), "domains")).UpdateOne(f.Ctx, bson.M{"_id": record}, bson.M{"$set": bson.M{"status": "removing"}})
	p := &providerFixture{attached: true, tls: true}
	scope := models.DomainScope{TenantID: d.TenantID, ProjectID: d.ProjectID}
	if err := ExcludeRemovedImport(f.Ctx, f.DB, in.Target, scope, d.ID, p, in.Operator, "Honor retired legacy source"); err == nil {
		t.Fatal("live legacy attachment was released")
	}
	p.attached = false
	if err := ExcludeRemovedImport(f.Ctx, f.DB, in.Target, scope, d.ID, p, in.Operator, "Honor retired legacy source"); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.DB.Collection("project_domains").CountDocuments(f.Ctx, bson.M{"_id": d.ID}); n != 0 {
		t.Fatal("explicit retired import remains claimed")
	}
	if p.attaches != 0 || p.detaches != 0 {
		t.Fatal("exclusion mutated provider infrastructure")
	}
	if err := Reconcile(f.Ctx, f.DB, in.Target, p, dnsFixture{}, false); err != nil {
		t.Fatal(err)
	}
	if err := Cutover(f.Ctx, f.DB, in.Target.ID); err != nil {
		t.Fatal(err)
	}
}
