//go:build integration

package domainmigration

import (
	"context"
	"errors"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
	"time"
)

type providerFixture struct {
	attached bool
	attaches int
	detaches int
	tls      bool
}

func (p *providerFixture) Inspect(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error) {
	r := models.DomainObservation{Status: models.DomainReady, CheckedAt: time.Now(), Source: "fixture"}
	state := models.ProviderDomainState{Attached: p.attached, Ownership: r, DNS: r, TLS: r, Routing: r}
	if !p.tls {
		state.TLS.Status = models.DomainPending
	}
	return state, nil
}
func (p *providerFixture) Attach(ctx context.Context, target models.DomainDeploymentTarget, host string) (models.ProviderDomainState, error) {
	p.attaches++
	p.attached = true
	return p.Inspect(ctx, target, host)
}
func (p *providerFixture) Verify(ctx context.Context, target models.DomainDeploymentTarget, host string) (models.ProviderDomainState, error) {
	return p.Inspect(ctx, target, host)
}
func (p *providerFixture) Detach(context.Context, models.DomainDeploymentTarget, string) error {
	p.detaches++
	p.attached = false
	return nil
}

type dnsFixture map[string][]string

func (d dnsFixture) LookupTXT(_ context.Context, name string) ([]string, error) { return d[name], nil }
func migrationFixture(t *testing.T) (*testmongo.Fixture, MigrationInput, primitive.ObjectID) {
	t.Helper()
	f := testmongo.New(t)
	tenant, project, schema, record, credential := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	for name, doc := range map[string]interface{}{
		"tenants":  bson.M{"_id": tenant, "slug": "acme", "isActive": true},
		"projects": bson.M{"_id": project, "tenantId": tenant, "slug": "store", "isActive": true},
		utils.GetProjectCollectionName(tenant.Hex(), project.Hex(), "containers"): models.ContainerModel{ID: schema, TenantID: &tenant, ProjectID: &project, SchemaName: "domains", Workflows: []models.DynamicWorkflow{{Name: "verify", IsActive: true, Steps: []models.DynamicWorkflowStep{{Type: "call_api", IsActive: true, Config: map[string]interface{}{"credentialId": credential.Hex(), "url": "https://api.vercel.com/v9/projects/prj_fixture/domains/example.com/verify"}}}}}},
		utils.GetProjectCollectionName(tenant.Hex(), project.Hex(), "domains"):    bson.M{"_id": record, "hostname": "example.com", "projectKey": "store", "status": "active", "isPrimary": true, "txtValue": "old-proof"},
		"external_api_credentials": models.ExternalAPICredential{ID: credential, TenantID: tenant, ProjectID: project, Scope: "project", AllowedDomains: []string{"api.vercel.com"}, EncryptedSecret: "fixture-ciphertext"},
	} {
		if _, err := f.DB.Collection(name).InsertOne(f.Ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	in := MigrationInput{Target: models.DomainDeploymentTarget{ID: "website", Provider: "vercel", ProjectID: "prj_fixture", TokenEnv: "FIXTURE_PROVIDER_TOKEN", TenantIDs: []primitive.ObjectID{tenant}, BaseDomains: []string{"platform.example.com"}}, Sources: []models.DomainLegacySource{{TenantID: tenant, ProjectID: project, SchemaID: schema}}, CredentialIDs: []primitive.ObjectID{credential}, Operator: "fixture-operator", Reason: "Migrate fixture domains"}
	return f, in, record
}
func stageFixture(t *testing.T, f *testmongo.Fixture, in MigrationInput) models.ProjectDomain {
	t.Helper()
	report, err := Preflight(f.Ctx, f.DB, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Conflicts) != 0 {
		t.Fatalf("preflight conflicts: %v", report.Conflicts)
	}
	if err = Stage(f.Ctx, f.DB, report); err != nil {
		t.Fatal(err)
	}
	var d models.ProjectDomain
	if err = f.DB.Collection("project_domains").FindOne(f.Ctx, bson.M{}).Decode(&d); err != nil {
		t.Fatal(err)
	}
	return d
}
func fenceFixture(t *testing.T, f *testmongo.Fixture, in MigrationInput) {
	t.Helper()
	impact, err := CredentialImpact(f.Ctx, f.DB, in.Target.ID)
	if err != nil {
		t.Fatal(err)
	}
	evidence := RetirementEvidence{Operator: in.Operator, Reason: in.Reason, ImpactHash: impact.Hash, ProviderRevocationReference: "fixture-provider-terminal-token-revocation", DeploymentDrainReference: "fixture-all-legacy-workers-upgraded-and-drained", OtherWorkloadsSeparated: true}
	if err = Fence(f.Ctx, f.DB, in.Target.ID, evidence); err != nil {
		t.Fatal(err)
	}
}
func TestDomainMigrationDryRunIdempotenceAndFreshOwnership(t *testing.T) {
	f, in, _ := migrationFixture(t)
	report, err := Preflight(f.Ctx, f.DB, in)
	if err != nil || len(report.Conflicts) != 0 {
		t.Fatalf("preflight: %+v %v", report, err)
	}
	if n, _ := f.DB.Collection("project_domains").CountDocuments(f.Ctx, bson.M{}); n != 0 {
		t.Fatal("dry run wrote claims")
	}
	if err = Stage(f.Ctx, f.DB, report); err != nil {
		t.Fatal(err)
	}
	if err = Stage(f.Ctx, f.DB, report); err != nil {
		t.Fatal(err)
	}
	var d models.ProjectDomain
	_ = f.DB.Collection("project_domains").FindOne(f.Ctx, bson.M{}).Decode(&d)
	if n, _ := f.DB.Collection("project_domains").CountDocuments(f.Ctx, bson.M{}); n != 1 {
		t.Fatalf("duplicate staged claims: %d", n)
	}
	if d.Status == "active" || d.Challenge.Value == "old-proof" || d.Challenge.Value == "" || !d.Imported {
		t.Fatalf("old verification bypassed native proof: %+v", d)
	}
	p := &providerFixture{attached: true, tls: true}
	if err = Reconcile(f.Ctx, f.DB, in.Target, p, dnsFixture{d.Challenge.Name: {"old-proof"}}, false); err != nil {
		t.Fatal(err)
	}
	if err = Cutover(f.Ctx, f.DB, in.Target.ID); err == nil {
		t.Fatal("cutover accepted unfenced or unverified import")
	}
	if p.attaches != 0 || p.detaches != 0 {
		t.Fatal("read-only staging changed provider attachment")
	}
	r := repositories.NewProjectDomainRepository(f.DB)
	if err = r.ExpireUnverifiedClaims(f.Ctx, time.Now().Add(73*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ := r.Get(f.Ctx, models.DomainScope{TenantID: d.TenantID, ProjectID: d.ProjectID}, d.ID)
	if got.Status == "removing" {
		t.Fatal("migration proof expiry detached legacy infrastructure")
	}
}
func TestDomainMigrationRejectsDuplicatesMalformedAndSourceScopeMismatch(t *testing.T) {
	for _, kind := range []string{"duplicate", "malformed", "scope"} {
		t.Run(kind, func(t *testing.T) {
			f, in, _ := migrationFixture(t)
			coll := f.DB.Collection(utils.GetProjectCollectionName(in.Sources[0].TenantID.Hex(), in.Sources[0].ProjectID.Hex(), "domains"))
			if kind == "duplicate" {
				_, _ = coll.InsertOne(f.Ctx, bson.M{"_id": primitive.NewObjectID(), "hostname": "example.com"})
			} else {
				value := bson.M{"hostname": "https://invalid.example/path"}
				if kind == "scope" {
					value = bson.M{"projectKey": "other-project"}
				}
				_, _ = coll.UpdateOne(f.Ctx, bson.M{}, bson.M{"$set": value})
			}
			report, err := Preflight(f.Ctx, f.DB, in)
			if err == nil && len(report.Conflicts) == 0 {
				t.Fatal("unsafe source accepted")
			}
			if err == nil && Stage(f.Ctx, f.DB, report) == nil {
				t.Fatal("unsafe report staged")
			}
		})
	}
}
func TestDomainMigrationFinalReconciliationAfterLegacyDetach(t *testing.T) {
	f, in, _ := migrationFixture(t)
	d := stageFixture(t, f, in)
	p := &providerFixture{attached: true, tls: true}
	dns := dnsFixture{d.Challenge.Name: {d.Challenge.Value}}
	if err := Reconcile(f.Ctx, f.DB, in.Target, p, dns, false); err != nil {
		t.Fatal(err)
	}
	fenceFixture(t, f, in)
	if err := Cutover(f.Ctx, f.DB, in.Target.ID); err == nil {
		t.Fatal("pre-fence readiness authorized cutover")
	}
	p.attached = false // A legacy detach finishes during the drain.
	if err := Reconcile(f.Ctx, f.DB, in.Target, p, dns, false); err != nil {
		t.Fatal(err)
	}
	if err := Cutover(f.Ctx, f.DB, in.Target.ID); err == nil {
		t.Fatal("absent provider attachment authorized cutover")
	}
	if err := Reconcile(f.Ctx, f.DB, in.Target, p, dns, true); err != nil {
		t.Fatal(err)
	}
	if p.attaches != 1 || p.detaches != 0 {
		t.Fatal("repair did not restore only the acknowledged migration attachment")
	}
	if err := Cutover(f.Ctx, f.DB, in.Target.ID); err != nil {
		t.Fatal(err)
	}
	var active models.ProjectDomain
	_ = f.DB.Collection("project_domains").FindOne(f.Ctx, bson.M{"_id": d.ID}).Decode(&active)
	var project models.Project
	_ = f.DB.Collection("projects").FindOne(f.Ctx, bson.M{"_id": d.ProjectID}).Decode(&project)
	if active.Status != "active" || project.PrimaryDomainID != d.ID {
		t.Fatal("verified primary intent was not preserved")
	}
}
func TestDomainMigrationChangedOrRemovedSourceNeverBlindlyReattached(t *testing.T) {
	f, in, record := migrationFixture(t)
	d := stageFixture(t, f, in)
	fenceFixture(t, f, in)
	_, _ = f.DB.Collection(utils.GetProjectCollectionName(d.TenantID.Hex(), d.ProjectID.Hex(), "domains")).DeleteOne(f.Ctx, bson.M{"_id": record})
	p := &providerFixture{tls: true}
	if err := Reconcile(f.Ctx, f.DB, in.Target, p, dnsFixture{d.Challenge.Name: {d.Challenge.Value}}, true); err == nil {
		t.Fatal("removed source was silently restored")
	}
	if p.attaches != 0 {
		t.Fatal("reattached an intentionally removed legacy address")
	}
	if err := Cutover(f.Ctx, f.DB, in.Target.ID); err == nil {
		t.Fatal("changed source authorized cutover")
	}
}
func TestDomainMigrationTargetBindingCannotChangeAfterStaging(t *testing.T) {
	f, in, _ := migrationFixture(t)
	_ = stageFixture(t, f, in)
	in.Target.ProjectID = "prj_other"
	report, err := Preflight(f.Ctx, f.DB, in)
	if err == nil && len(report.Conflicts) == 0 && Stage(f.Ctx, f.DB, report) == nil {
		t.Fatal("retargeted an existing authority")
	}
}
func TestDomainMigrationOutstandingLegacyMutationBlocksCutoverAndRepair(t *testing.T) {
	f, in, _ := migrationFixture(t)
	d := stageFixture(t, f, in)
	r := repositories.NewProjectDomainRepository(f.DB)
	op, err := r.BeginLegacyDomainOperation(f.Ctx, models.DomainLegacyDispatch{TenantID: d.TenantID, ProjectID: d.ProjectID, SchemaID: in.Sources[0].SchemaID, SchemaName: "domains", CredentialID: in.CredentialIDs[0], Hostname: d.Hostname, Method: "DELETE"})
	if err != nil || op == nil {
		t.Fatalf("dispatch ledger: %+v %v", op, err)
	}
	fenceFixture(t, f, in)
	p := &providerFixture{tls: true}
	if err = Reconcile(f.Ctx, f.DB, in.Target, p, dnsFixture{d.Challenge.Name: {d.Challenge.Value}}, true); !errors.Is(err, repositories.ErrDomainQuarantined) {
		t.Fatalf("uncertain old mutation repaired: %v", err)
	}
	if p.attaches != 0 {
		t.Fatal("older unresolved detach was raced by a new attach")
	}
	if err = Cutover(f.Ctx, f.DB, in.Target.ID); err == nil {
		t.Fatal("unsettled mutation allowed cutover")
	}
}
