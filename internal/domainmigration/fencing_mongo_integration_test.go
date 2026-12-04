//go:build integration

package domainmigration

import (
	"context"
	"errors"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
)

type blockingMigrationProvider struct {
	providerFixture
	started chan struct{}
	release chan struct{}
}

func (p *blockingMigrationProvider) Inspect(ctx context.Context, target models.DomainDeploymentTarget, host string) (models.ProviderDomainState, error) {
	close(p.started)
	select {
	case <-p.release:
		return p.providerFixture.Inspect(ctx, target, host)
	case <-ctx.Done():
		return models.ProviderDomainState{}, ctx.Err()
	}
}
func TestDomainMigrationReconciliationInvalidatesPriorEvidenceBeforeProviderReads(t *testing.T) {
	f, in, _ := migrationFixture(t)
	d := stageFixture(t, f, in)
	fenceFixture(t, f, in)
	dns := dnsFixture{d.Challenge.Name: {d.Challenge.Value}}
	if err := Reconcile(f.Ctx, f.DB, in.Target, &providerFixture{attached: true, tls: true}, dns, false); err != nil {
		t.Fatal(err)
	}
	p := &blockingMigrationProvider{providerFixture: providerFixture{attached: true, tls: true}, started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- Reconcile(f.Ctx, f.DB, in.Target, p, dns, false) }()
	select {
	case <-p.started:
	case <-f.Ctx.Done():
		t.Fatal("new reconciliation did not start")
	}
	err := Cutover(f.Ctx, f.DB, in.Target.ID)
	close(p.release)
	reconcileErr := <-done
	if err == nil {
		t.Fatal("old evidence authorized cutover during a new reconciliation")
	}
	if reconcileErr != nil {
		t.Fatal(reconcileErr)
	}
	if err = Cutover(f.Ctx, f.DB, in.Target.ID); err != nil {
		t.Fatal(err)
	}
}

func TestDomainMigrationFenceUsesStableSourceAndRetiredCredentialIDs(t *testing.T) {
	f, in, _ := migrationFixture(t)
	d := stageFixture(t, f, in)
	fenceFixture(t, f, in)
	r := repositories.NewProjectDomainRepository(f.DB)
	if err := r.CheckLegacyDomainWrite(f.Ctx, models.DomainLegacyDispatch{TenantID: d.TenantID, ProjectID: d.ProjectID, SchemaID: d.MigrationSourceID, SchemaName: "renamed-infrastructure"}); !errors.Is(err, repositories.ErrDomainAuthority) {
		t.Fatalf("schema rename bypassed fence: %v", err)
	}
	if err := r.CheckLegacyDomainWrite(f.Ctx, models.DomainLegacyDispatch{TenantID: d.TenantID, ProjectID: d.ProjectID, SchemaName: "domains"}); !errors.Is(err, repositories.ErrDomainAuthority) {
		t.Fatalf("old captured snapshot bypassed fence: %v", err)
	}
	if err := r.CheckLegacyDomainWrite(f.Ctx, models.DomainLegacyDispatch{TenantID: d.TenantID, ProjectID: d.ProjectID, SchemaID: primitive.NewObjectID(), SchemaName: "domains"}); err != nil {
		t.Fatalf("unrelated business schema was fenced: %v", err)
	}
	if _, err := r.BeginLegacyDomainOperation(f.Ctx, models.DomainLegacyDispatch{TenantID: d.TenantID, ProjectID: primitive.NewObjectID(), SchemaName: "copied-workflow", CredentialID: in.CredentialIDs[0], Method: "DELETE"}); !errors.Is(err, repositories.ErrDomainAuthority) {
		t.Fatalf("copying API steps recreated legacy authority: %v", err)
	}
}
func TestDomainMigrationTemplateSkipsOnlyExplicitInfrastructure(t *testing.T) {
	f, in, _ := migrationFixture(t)
	d := stageFixture(t, f, in)
	r := repositories.NewProjectDomainRepository(f.DB)
	infra := models.ContainerModel{ID: d.MigrationSourceID, SchemaName: "renamed-domains"}
	business := models.ContainerModel{ID: primitive.NewObjectID(), SchemaName: "domains"}
	got, err := r.FilterDomainTemplateContainers(f.Ctx, d.TenantID, d.ProjectID, []models.ContainerModel{infra, business})
	if err != nil || len(got) != 1 || got[0].ID != business.ID {
		t.Fatalf("template infrastructure filter: %+v %v", got, err)
	}
	if n, _ := f.DB.Collection("project_domains").CountDocuments(f.Ctx, bson.M{}); n != 1 {
		t.Fatal("filter copied a native claim")
	}
}
func TestDomainMigrationCutoverRejectsChangedObservationVersion(t *testing.T) {
	f, in, _ := migrationFixture(t)
	d := stageFixture(t, f, in)
	fenceFixture(t, f, in)
	if err := Reconcile(f.Ctx, f.DB, in.Target, &providerFixture{attached: true, tls: true}, dnsFixture{d.Challenge.Name: {d.Challenge.Value}}, false); err != nil {
		t.Fatal(err)
	}
	_, _ = f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": d.ID}, bson.M{"$inc": bson.M{"version": 1}})
	if err := Cutover(f.Ctx, f.DB, in.Target.ID); err == nil {
		t.Fatal("observation version race authorized cutover")
	}
}
func TestDomainMigrationCredentialImpactIncludesUnrelatedGrantsAndCopiedSteps(t *testing.T) {
	f, in, _ := migrationFixture(t)
	_ = stageFixture(t, f, in)
	project := primitive.NewObjectID()
	_, _ = f.DB.Collection("external_api_credential_grants").InsertOne(f.Ctx, models.ExternalAPICredentialGrant{CredentialID: in.CredentialIDs[0], TenantID: in.Sources[0].TenantID, ProjectID: project})
	impact, err := CredentialImpact(f.Ctx, f.DB, in.Target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(impact.Credentials) != 1 || len(impact.Credentials[0].ProjectIDs) != 2 || len(impact.Credentials[0].Usages) != 1 {
		t.Fatalf("incomplete impact: %+v", impact)
	}
	evidence := RetirementEvidence{Operator: in.Operator, Reason: in.Reason, ImpactHash: impact.Hash, ProviderRevocationReference: "provider-terminal-revocation", DeploymentDrainReference: "all-old-workers-and-dispatched-calls-accounted", OtherWorkloadsSeparated: true}
	_, _ = f.DB.Collection("external_api_credential_grants").InsertOne(f.Ctx, models.ExternalAPICredentialGrant{CredentialID: in.CredentialIDs[0], TenantID: in.Sources[0].TenantID, ProjectID: primitive.NewObjectID()})
	if err = Fence(f.Ctx, f.DB, in.Target.ID, evidence); err == nil {
		t.Fatal("stale impact report retired newly granted workloads")
	}
}

func TestDomainMigrationExistingGrantGuardCanBeStagedAndNeverReopened(t *testing.T) {
	f, in, _ := migrationFixture(t)
	r := repositories.NewProjectDomainRepository(f.DB)
	previous := repositories.ConfiguredDomainAuthorityRepository()
	repositories.ConfigureDomainAuthorityRepository(r)
	t.Cleanup(func() { repositories.ConfigureDomainAuthorityRepository(previous) })
	_, _ = f.DB.Collection("external_api_credentials").UpdateOne(f.Ctx, bson.M{"_id": in.CredentialIDs[0]}, bson.M{"$set": bson.M{"scope": "tenant"}, "$unset": bson.M{"projectId": ""}})
	dynamic := repositories.NewDynamicRepositoryWithDatabase(f.DB)
	if err := dynamic.GrantExternalAPICredential(f.Ctx, in.Sources[0].TenantID.Hex(), in.CredentialIDs[0].Hex(), in.Sources[0].ProjectID.Hex(), primitive.NewObjectID()); err != nil {
		t.Fatal(err)
	}
	_ = stageFixture(t, f, in)
	fenceFixture(t, f, in)
	// Even a later credential metadata reset cannot reopen the retired grant.
	_, _ = f.DB.Collection("external_api_credentials").UpdateOne(f.Ctx, bson.M{"_id": in.CredentialIDs[0]}, bson.M{"$unset": bson.M{"revokedAt": ""}})
	if err := dynamic.GrantExternalAPICredential(f.Ctx, in.Sources[0].TenantID.Hex(), in.CredentialIDs[0].Hex(), in.Sources[0].ProjectID.Hex(), primitive.NewObjectID()); !errors.Is(err, repositories.ErrDomainAuthority) {
		t.Fatalf("retired grant reopened: %v", err)
	}
}
func TestDomainMigrationCopiedOutboxAttemptIsQuarantinedBeforeCutover(t *testing.T) {
	f, in, _ := migrationFixture(t)
	d := stageFixture(t, f, in)
	job := models.DynamicOutboxEvent{ID: primitive.NewObjectID(), TenantID: d.TenantID.Hex(), ProjectID: primitive.NewObjectID().Hex(), SchemaName: "copied-business-workflow", Operation: models.DynamicOutboxOperationWorkflowStep, Status: "processing", Attempts: 1, Payload: models.DynamicOutboxPayload{StepType: "call_api", Config: map[string]interface{}{"credentialId": in.CredentialIDs[0].Hex(), "method": "DELETE", "url": "https://api.vercel.com/v9/projects/prj_fixture/domains/example.com"}}}
	_, _ = f.DB.Collection("dynamic_outbox").InsertOne(f.Ctx, job)
	fenceFixture(t, f, in)
	if n, _ := f.DB.Collection("project_domain_legacy_operations").CountDocuments(f.Ctx, bson.M{"outboxEventId": job.ID, "outcome": "ambiguous"}); n != 1 {
		t.Fatal("copied old provider mutation escaped the drain inventory")
	}
	if err := Reconcile(f.Ctx, f.DB, in.Target, &providerFixture{attached: true, tls: true}, dnsFixture{d.Challenge.Name: {d.Challenge.Value}}, false); !errors.Is(err, repositories.ErrDomainQuarantined) {
		t.Fatalf("copied old provider mutation authorized cutover: %v", err)
	}
}
