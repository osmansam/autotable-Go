//go:build integration

package domainmigration

import (
	"encoding/json"
	"errors"
	"fmt"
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

func TestDomainRecoveryOperatorRetriesSettledFailedRemovalAfterProjectDeletion(t *testing.T) {
	f, target, _, prior := recoveryFixture(t)
	r := repositories.NewProjectDomainRepository(f.DB)
	scope := models.DomainScope{TenantID: prior.TenantID, ProjectID: prior.ProjectID}
	ready := models.DomainObservation{Status: models.DomainReady, Source: "fixture", CheckedAt: time.Now()}
	if _, err := f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": prior.ID}, bson.M{"$set": bson.M{"ownershipStatus": ready, "attachmentProvenance": "created"}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := r.PrepareProjectDomainDeletion(f.Ctx, scope, now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.Collection("projects").DeleteOne(f.Ctx, bson.M{"_id": scope.ProjectID}); err != nil {
		t.Fatal(err)
	}
	p := &providerFixture{attached: true, tls: true, detachError: &services.DomainProviderError{Code: "provider_credential_unavailable", Permanent: true}}
	worker := services.NewProjectDomainWorker(r, p, dnsFixture{}, models.ProjectDomainConfig{Enabled: true, Policy: models.DefaultDomainPolicy(), Targets: []models.DomainDeploymentTarget{target}})
	if _, err := worker.ProcessNext(f.Ctx, "initial-cleanup", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	failed, err := r.Get(f.Ctx, scope, prior.ID)
	if err != nil || failed.OperationState != "failed" {
		t.Fatalf("known removal failure not retained: %+v %v", failed, err)
	}
	p.detachError = nil
	if err = ResumeQuarantined(f.Ctx, f.DB, target, scope.TenantID, scope.ProjectID, prior.ID, "support-operator", "Credentials repaired; retry settled orphan cleanup"); err != nil {
		t.Fatalf("supported operator path cannot retry orphan removal: %v", err)
	}
	if _, err = worker.ProcessNext(f.Ctx, "retried-cleanup", now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Get(f.Ctx, scope, prior.ID); !errors.Is(err, repositories.ErrDomainNotFound) || p.attached {
		t.Fatalf("orphan cleanup never released settled claim: %v attached=%v", err, p.attached)
	}
	if n, err := f.DB.Collection("project_domain_operator_events").CountDocuments(f.Ctx, bson.M{"operator": "support-operator", "details.domainId": prior.ID}); err != nil || n != 1 {
		t.Fatalf("support requeue missing audit: %d %v", n, err)
	}
}

func TestDomainRecoveryLateAmbiguityCannotRequarantineSettledNewWork(t *testing.T) {
	for _, inFlight := range []bool{false, true} {
		t.Run(fmt.Sprintf("new-inflight=%v", inFlight), func(t *testing.T) {
			f, target, _, prior := recoveryFixture(t)
			r := repositories.NewProjectDomainRepository(f.DB)
			scope := models.DomainScope{TenantID: prior.TenantID, ProjectID: prior.ProjectID}
			ready := models.DomainObservation{Status: models.DomainReady, CheckedAt: time.Now(), Source: "fixture"}
			if _, err := f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": prior.ID}, bson.M{"$set": bson.M{"ownershipStatus": ready}}); err != nil {
				t.Fatal(err)
			}
			oldJob, err := r.LeaseNext(f.Ctx, "old-worker", prior.CreatedAt)
			if err != nil {
				t.Fatal(err)
			}
			oldOperation, err := r.RecordDispatch(f.Ctx, models.DomainOperationInput{Job: *oldJob, Kind: "attach", Now: prior.CreatedAt, TargetBinding: models.DomainTargetBinding(target)})
			if err != nil {
				t.Fatal(err)
			}
			if err = r.MarkOperationAmbiguous(f.Ctx, *oldOperation, *oldJob, prior.CreatedAt); err != nil {
				t.Fatal(err)
			}
			evidence := TerminalEvidence{Operator: "operator", Reason: "Exact operation proven applied", Kind: "provider-terminal", Reference: "provider-case-terminal", DomainID: prior.ID, Operations: []TerminalOperation{{ID: oldOperation.ID, Generation: oldOperation.Version, Kind: oldOperation.Kind, Outcome: "applied"}}}
			if err = ResolveTerminalEvidence(f.Ctx, f.DB, target.ID, evidence); err != nil {
				t.Fatal(err)
			}
			if err = ResumeQuarantined(f.Ctx, f.DB, target, scope.TenantID, scope.ProjectID, prior.ID, "operator", "Resume settled native work"); err != nil {
				t.Fatal(err)
			}
			worker := services.NewProjectDomainWorker(r, &providerFixture{attached: true, tls: true}, dnsFixture{}, models.ProjectDomainConfig{Enabled: true, Policy: models.DefaultDomainPolicy(), Targets: []models.DomainDeploymentTarget{target}})
			now := time.Now().UTC()
			if _, err = worker.ProcessNext(f.Ctx, "resumed", now); err != nil {
				t.Fatal(err)
			}
			active, err := r.Get(f.Ctx, scope, prior.ID)
			if err != nil || active.Status != "active" {
				t.Fatalf("support recovery did not activate: %+v %v", active, err)
			}
			if _, err = r.SetPrimary(f.Ctx, models.DomainMutationInput{Scope: scope, DomainID: prior.ID, ActorID: primitive.NewObjectID(), Now: now, Policy: models.DefaultDomainPolicy()}); err != nil {
				t.Fatal(err)
			}
			var newOperation *models.DomainOperation
			if inFlight {
				now = now.Add(time.Minute)
				if _, err = r.QueueVerification(f.Ctx, models.DomainMutationInput{Scope: scope, DomainID: prior.ID, ActorID: primitive.NewObjectID(), Now: now, Policy: models.DefaultDomainPolicy()}); err != nil {
					t.Fatal(err)
				}
				job, e := r.LeaseNext(f.Ctx, "new-worker", now)
				if e != nil || job == nil {
					t.Fatalf("new job: %+v %v", job, e)
				}
				newOperation, err = r.RecordDispatch(f.Ctx, models.DomainOperationInput{Job: *job, Kind: "verify", Now: now, TargetBinding: models.DomainTargetBinding(target)})
				if err != nil {
					t.Fatal(err)
				}
			}
			// The old HTTP response can arrive after authoritative settlement and resume.
			if err = r.MarkOperationAmbiguous(f.Ctx, *oldOperation, *oldJob, now.Add(time.Second)); err != nil && !errors.Is(err, repositories.ErrDomainVersion) {
				t.Fatal(err)
			}
			got, err := r.Get(f.Ctx, scope, prior.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.OperationState == "quarantined" || got.Version != active.Version {
				t.Fatalf("settled old attempt re-quarantined recovered generation: %+v", got)
			}
			var project models.Project
			if err = f.DB.Collection("projects").FindOne(f.Ctx, bson.M{"_id": scope.ProjectID}).Decode(&project); err != nil || project.PrimaryDomainID != prior.ID {
				t.Fatalf("late old result cleared current primary: %+v %v", project, err)
			}
			if inFlight {
				var op models.DomainOperation
				if err = f.DB.Collection("project_domain_operations").FindOne(f.Ctx, bson.M{"_id": newOperation.ID}).Decode(&op); err != nil || op.Outcome != "dispatched" {
					t.Fatalf("late old result changed newer operation: %+v %v", op, err)
				}
			}
		})
	}
}
func TestDomainRecoveryGenuineOldAmbiguityStillFencesNewRemovalGeneration(t *testing.T) {
	f, target, _, prior := recoveryFixture(t)
	r := repositories.NewProjectDomainRepository(f.DB)
	scope := models.DomainScope{TenantID: prior.TenantID, ProjectID: prior.ProjectID}
	job, err := r.LeaseNext(f.Ctx, "old", prior.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	op, err := r.RecordDispatch(f.Ctx, models.DomainOperationInput{Job: *job, Kind: "attach", Now: prior.CreatedAt, TargetBinding: models.DomainTargetBinding(target)})
	if err != nil {
		t.Fatal(err)
	}
	removing, err := r.BeginRemoval(f.Ctx, models.DomainMutationInput{Scope: scope, DomainID: prior.ID, ActorID: primitive.NewObjectID(), Now: time.Now(), Policy: models.DefaultDomainPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if removing.Version == op.Version {
		t.Fatal("test did not advance desired generation")
	}
	if err = r.MarkOperationAmbiguous(f.Ctx, *op, *job, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(f.Ctx, scope, prior.ID)
	if err != nil || got.OperationState != "quarantined" || got.Version != removing.Version {
		t.Fatalf("genuine older mutation lost barrier: %+v %v", got, err)
	}
}
