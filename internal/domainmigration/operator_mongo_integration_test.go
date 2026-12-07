//go:build integration

package domainmigration

import (
	"fmt"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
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

func TestDomainOperatorStatusRemainsUsableWithLargeSettledHistory(t *testing.T) {
	f, target, _, prior := recoveryFixture(t)
	for _, name := range []string{"project_domain_operations", "project_domain_legacy_operations"} {
		rows := make([]interface{}, 10001)
		for i := range rows {
			rows[i] = bson.M{"_id": primitive.NewObjectID(), "jobId": primitive.NewObjectID(), "leaseId": primitive.NewObjectID(), "targetId": target.ID, "domainId": prior.ID, "version": int64(1), "generation": int64(1), "kind": "attach", "method": "POST", "outcome": "succeeded"}
		}
		if _, err := f.DB.Collection(name).InsertMany(f.Ctx, rows); err != nil {
			t.Fatal(err)
		}
	}
	nativeID, legacyID := primitive.NewObjectID(), primitive.NewObjectID()
	if _, err := f.DB.Collection("project_domain_operations").InsertOne(f.Ctx, models.DomainOperation{ID: nativeID, DomainID: prior.ID, TargetID: target.ID, Version: 1, Kind: "attach", Outcome: "ambiguous"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.Collection("project_domain_legacy_operations").InsertOne(f.Ctx, models.DomainLegacyOperation{ID: legacyID, TargetID: target.ID, Generation: 1, Method: "POST", Outcome: "dispatched"}); err != nil {
		t.Fatal(err)
	}
	status, err := Status(f.Ctx, f.DB, target.ID)
	if err != nil {
		t.Fatalf("historical volume hid current quarantine evidence: %v", err)
	}
	if len(status.Operations) != 2 {
		t.Fatalf("status did not focus on outstanding evidence: %d", len(status.Operations))
	}
	found := map[primitive.ObjectID]bool{}
	for _, operation := range status.Operations {
		found[operation.ID] = true
	}
	if !found[nativeID] || !found[legacyID] {
		t.Fatal("status omitted exact unsettled operation IDs")
	}
}
func TestDomainMigrationFenceIgnoresLargeUnrelatedOutboxInventory(t *testing.T) {
	f, in, _ := migrationFixture(t)
	_ = stageFixture(t, f, in)
	source := in.Sources[0]
	rows := make([]interface{}, 10001)
	for i := range rows {
		rows[i] = models.DynamicOutboxEvent{ID: primitive.NewObjectID(), TenantID: source.TenantID.Hex(), ProjectID: primitive.NewObjectID().Hex(), SchemaName: "business", Operation: models.DynamicOutboxOperationWorkflowStep, Status: "pending"}
	}
	if _, err := f.DB.Collection("dynamic_outbox").InsertMany(f.Ctx, rows); err != nil {
		t.Fatal(err)
	}
	related := models.DynamicOutboxEvent{ID: primitive.NewObjectID(), TenantID: source.TenantID.Hex(), ProjectID: source.ProjectID.Hex(), SchemaName: "domains", Operation: models.DynamicOutboxOperationWorkflowStep, Status: "pending", Payload: models.DynamicOutboxPayload{SourceContainerID: source.SchemaID}}
	if _, err := f.DB.Collection("dynamic_outbox").InsertOne(f.Ctx, related); err != nil {
		t.Fatal(err)
	}
	impact, err := CredentialImpact(f.Ctx, f.DB, in.Target.ID)
	if err != nil {
		t.Fatal(err)
	}
	evidence := RetirementEvidence{Operator: in.Operator, Reason: in.Reason, ImpactHash: impact.Hash, ProviderRevocationReference: "fixture-terminal-revocation", DeploymentDrainReference: "fixture-old-workers-drained", OtherWorkloadsSeparated: true}
	if err = Fence(f.Ctx, f.DB, in.Target.ID, evidence); err != nil {
		t.Fatalf("unrelated global volume blocked small target migration: %v", err)
	}
	var got models.DynamicOutboxEvent
	if err = f.DB.Collection("dynamic_outbox").FindOne(f.Ctx, bson.M{"_id": related.ID}).Decode(&got); err != nil || got.Status != "domain_fenced" {
		t.Fatalf("related job beyond old global limit escaped: %+v %v", got, err)
	}
	if count, e := f.DB.Collection("dynamic_outbox").CountDocuments(f.Ctx, bson.M{"status": "pending"}); e != nil || count != 10001 {
		t.Fatalf("unrelated jobs were changed: %d %v", count, e)
	}
}

func TestDomainOperatorStatusPaginationCompletesTargetInventory(t *testing.T) {
	f, target, _, prior := recoveryFixture(t)
	for i := 0; i < 2; i++ {
		if _, err := f.DB.Collection("project_domains").InsertOne(f.Ctx, models.ProjectDomain{ID: primitive.NewObjectID(), TenantID: prior.TenantID, ProjectID: prior.ProjectID, Hostname: fmt.Sprintf("status-%d.example.test", i), DeploymentTargetID: target.ID}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"project_domain_operations", "project_domain_legacy_operations"} {
		for i := 0; i < 5; i++ {
			if _, err := f.DB.Collection(name).InsertOne(f.Ctx, bson.M{"_id": primitive.NewObjectID(), "jobId": primitive.NewObjectID(), "leaseId": primitive.NewObjectID(), "targetId": target.ID, "outcome": "succeeded"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	operations := map[primitive.ObjectID]bool{}
	for page := 1; page <= 3; page++ {
		status, err := Status(f.Ctx, f.DB, target.ID, StatusOptions{Page: page, Limit: 2, IncludeHistory: true})
		if err != nil {
			t.Fatal(err)
		}
		if status.Page != page || status.Limit != 2 || status.DomainTotal != 3 || status.NativeOperationTotal != 5 || status.LegacyOperationTotal != 5 || status.HasMore != (page < 3) || len(status.Domains) > 2 || len(status.Operations) > 4 {
			t.Fatalf("incorrect bounded inventory page%d: %+v", page, status)
		}
		for _, operation := range status.Operations {
			if operations[operation.ID] {
				t.Fatal("duplicate operation across pages")
			}
			operations[operation.ID] = true
		}
	}
	if len(operations) != 10 {
		t.Fatalf("history pagination lost operations: %d", len(operations))
	}
	if _, err := Status(f.Ctx, f.DB, target.ID, StatusOptions{Page: -1, Limit: 2}); err == nil {
		t.Fatal("negative page accepted")
	}
}
