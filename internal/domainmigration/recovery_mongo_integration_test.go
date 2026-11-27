//go:build integration

package domainmigration

import (
	"encoding/json"
	"errors"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
	"testing"
	"time"
)

func recoveryFixture(t *testing.T) (*testmongo.Fixture, models.DomainDeploymentTarget, models.DomainScope, *models.ProjectDomain) {
	t.Helper()
	f := testmongo.New(t)
	r := repositories.NewProjectDomainRepository(f.DB)
	if err := r.EnsureIndexes(f.Ctx); err != nil {
		t.Fatal(err)
	}
	tenant, priorProject, destination := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	target := models.DomainDeploymentTarget{ID: "website", Provider: "vercel", ProjectID: "prj_fixture", TokenEnv: "FIXTURE_PROVIDER", TenantIDs: []primitive.ObjectID{tenant}, BaseDomains: []string{"platform.example.com"}}
	_, _ = f.DB.Collection("tenants").InsertOne(f.Ctx, bson.M{"_id": tenant, "isActive": true, "slug": "acme"})
	for _, p := range []primitive.ObjectID{priorProject, destination} {
		_, _ = f.DB.Collection("projects").InsertOne(f.Ctx, bson.M{"_id": p, "tenantId": tenant, "isActive": true, "slug": "p-" + p.Hex()})
	}
	_, _ = f.DB.Collection("project_domain_authorities").InsertOne(f.Ctx, models.DomainAuthority{ID: target.ID, BindingHash: models.DomainTargetBinding(target), Mode: "native", Generation: 1})
	old, err := r.Reserve(f.Ctx, models.DomainReservationInput{Scope: models.DomainScope{TenantID: tenant, ProjectID: priorProject}, TargetID: target.ID, Hostname: "recover.example.com", ActorID: primitive.NewObjectID(), Now: time.Now().Add(-73 * time.Hour), Policy: models.DefaultDomainPolicy(), Allowance: models.DomainAllowance{ProjectLimit: 10, TenantLimit: 100}, Challenge: models.DomainDNSRecord{Type: "TXT", Value: "old-owner-proof"}})
	if err != nil {
		t.Fatal(err)
	}
	return f, target, models.DomainScope{TenantID: tenant, ProjectID: destination}, old
}
func TestDomainRecoveryFreshProofWaitsForSettledCleanupWithoutOwnerDisclosure(t *testing.T) {
	f, target, destination, prior := recoveryFixture(t)
	input := RecoveryInput{Destination: destination, Hostname: prior.Hostname, Operator: "operator", Reason: "Recover expired unverified reservation"}
	challenge, err := RequestRecoveryChallenge(f.Ctx, f.DB, target, input)
	if err != nil {
		t.Fatal(err)
	}
	if challenge.Challenge.Value == "old-owner-proof" {
		t.Fatal("recovery reused old TXT proof")
	}
	if _, err = Recover(f.Ctx, f.DB, target, models.DefaultDomainPolicy(), challenge.ID, dnsFixture{challenge.Challenge.Name: {"old-owner-proof"}}, input.Operator, input.Reason); err == nil {
		t.Fatal("old TXT proof authorized recovery")
	}
	dns := dnsFixture{challenge.Challenge.Name: {challenge.Challenge.Value}}
	result, err := Recover(f.Ctx, f.DB, target, models.DefaultDomainPolicy(), challenge.ID, dns, input.Operator, input.Reason)
	if err != nil || result.State != "cleanup_pending" {
		t.Fatalf("cleanup not required: %+v %v", result, err)
	}
	output, _ := json.Marshal(result)
	if strings.Contains(string(output), prior.ProjectID.Hex()) || strings.Contains(string(output), prior.ID.Hex()) {
		t.Fatal("recovery output disclosed prior ownership")
	}
	r := repositories.NewProjectDomainRepository(f.DB)
	if _, err = r.Get(f.Ctx, models.DomainScope{TenantID: prior.TenantID, ProjectID: prior.ProjectID}, prior.ID); err != nil {
		t.Fatal("claim released before cleanup")
	}
	p := &providerFixture{tls: true}
	worker := services.NewProjectDomainWorker(r, p, dns, models.ProjectDomainConfig{Enabled: true, Policy: models.DefaultDomainPolicy(), Targets: []models.DomainDeploymentTarget{target}})
	for i := 0; i < 3; i++ {
		if _, err = worker.ProcessNext(f.Ctx, "cleanup", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	result, err = Recover(f.Ctx, f.DB, target, models.DefaultDomainPolicy(), challenge.ID, dns, input.Operator, input.Reason)
	if err != nil || result.State != "queued" || result.DomainID.IsZero() {
		t.Fatalf("fresh reservation: %+v %v", result, err)
	}
	fresh, err := r.Get(f.Ctx, destination, result.DomainID)
	if err != nil || fresh.Challenge.Value != challenge.Challenge.Value || fresh.ID == prior.ID || fresh.Status == "active" {
		t.Fatalf("invalid recovered claim: %+v %v", fresh, err)
	}
	if p.detaches != 0 || p.attaches != 0 {
		t.Fatal("unknown/unattached infrastructure was mutated during recovery cleanup")
	}
}
func TestDomainRecoveryCannotPreemptActiveOwnedQuarantinedOrImportedClaims(t *testing.T) {
	for _, state := range []bson.M{{"status": "active"}, {"ownershipStatus.status": models.DomainReady}, {"operationState": "quarantined"}, {"imported": true}} {
		t.Run(digest(state)[:8], func(t *testing.T) {
			f, target, scope, prior := recoveryFixture(t)
			_, _ = f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": prior.ID}, bson.M{"$set": state})
			if _, err := RequestRecoveryChallenge(f.Ctx, f.DB, target, RecoveryInput{Destination: scope, Hostname: prior.Hostname, Operator: "operator", Reason: "Proof cannot bypass protected claim"}); !errors.Is(err, repositories.ErrDomainConflict) {
				t.Fatalf("protected claim was preemptible: %v", err)
			}
		})
	}
}
func TestDomainRecoveryProofCannotWinOverNewOwnershipOrInactiveDestination(t *testing.T) {
	f, target, scope, prior := recoveryFixture(t)
	challenge, err := RequestRecoveryChallenge(f.Ctx, f.DB, target, RecoveryInput{Destination: scope, Hostname: prior.Hostname, Operator: "operator", Reason: "Check concurrent ownership"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": prior.ID}, bson.M{"$set": bson.M{"ownershipStatus.status": models.DomainReady}})
	if _, err = Recover(f.Ctx, f.DB, target, models.DefaultDomainPolicy(), challenge.ID, dnsFixture{challenge.Challenge.Name: {challenge.Challenge.Value}}, "operator", "Check concurrent ownership"); err == nil {
		t.Fatal("newly proven ownership was removed")
	}
	_, _ = f.DB.Collection("projects").UpdateOne(f.Ctx, bson.M{"_id": scope.ProjectID}, bson.M{"$set": bson.M{"isActive": false}})
	if _, err = Recover(f.Ctx, f.DB, target, models.DefaultDomainPolicy(), challenge.ID, dnsFixture{challenge.Challenge.Name: {challenge.Challenge.Value}}, "operator", "Check inactive destination"); err == nil {
		t.Fatal("inactive destination accepted recovery")
	}
}
func TestDomainRecoveryTerminalEvidenceMustMatchExactOperationAndNeverAutoActivates(t *testing.T) {
	f, target, _, prior := recoveryFixture(t)
	r := repositories.NewProjectDomainRepository(f.DB)
	j, err := r.LeaseNext(f.Ctx, "lost-worker", prior.CreatedAt)
	if err != nil || j == nil {
		t.Fatal(err)
	}
	op, err := r.RecordDispatch(f.Ctx, models.DomainOperationInput{Job: *j, Kind: "attach", Now: prior.CreatedAt, TargetBinding: models.DomainTargetBinding(target)})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.MarkOperationAmbiguous(f.Ctx, *op, *j, prior.CreatedAt); err != nil {
		t.Fatal(err)
	}
	evidence := TerminalEvidence{Operator: "operator", Reason: "Provider proved exact operation terminal", Kind: "provider-terminal", Reference: "provider-case-123", DomainID: prior.ID, Operations: []TerminalOperation{{ID: op.ID, Generation: op.Version, Kind: op.Kind, Outcome: "not_applied"}}}
	wrong := evidence
	wrong.DomainID = primitive.NewObjectID()
	if err = ResolveTerminalEvidence(f.Ctx, f.DB, target.ID, wrong); err == nil {
		t.Fatal("other claim evidence cleared quarantine")
	}
	wrong = evidence
	wrong.Kind = "404-snapshot"
	if err = ResolveTerminalEvidence(f.Ctx, f.DB, target.ID, wrong); err == nil {
		t.Fatal("404 snapshot cleared quarantine")
	}
	if err = ResolveTerminalEvidence(f.Ctx, f.DB, target.ID, evidence); err != nil {
		t.Fatal(err)
	}
	got, _ := r.Get(f.Ctx, models.DomainScope{TenantID: prior.TenantID, ProjectID: prior.ProjectID}, prior.ID)
	if got.OperationState != "quarantined" || got.Status == "active" {
		t.Fatal("terminal evidence alone resumed routing")
	}
	if err = ResumeQuarantined(f.Ctx, f.DB, target, prior.TenantID, prior.ProjectID, prior.ID, "operator", "Resume settled cleanup"); err != nil {
		t.Fatal(err)
	}
	got, _ = r.Get(f.Ctx, models.DomainScope{TenantID: prior.TenantID, ProjectID: prior.ProjectID}, prior.ID)
	if got.Status != "removing" || got.OperationState != "queued" {
		t.Fatal("expired unverified claim did not resume cleanup")
	}
}
