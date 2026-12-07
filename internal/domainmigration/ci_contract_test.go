package domainmigration

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

// These tests use the driver's mock wire transport. No MongoDB instance or
// provider credentials are used, and command assertions check the query contract.
func migrationDoc(t testing.TB, value interface{}) bson.D {
	t.Helper()
	raw, err := bson.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var doc bson.D
	if err = bson.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func migrationCursor(mt *mtest.T, collection string, values ...interface{}) bson.D {
	docs := make([]bson.D, len(values))
	for i, value := range values {
		docs[i] = migrationDoc(mt, value)
	}
	return mtest.CreateCursorResponse(0, mt.DB.Name()+"."+collection, mtest.FirstBatch, docs...)
}

func migrationCount(mt *mtest.T, collection string, count int64) bson.D {
	return migrationCursor(mt, collection, bson.M{"n": count})
}

func migrationTarget() models.DomainDeploymentTarget {
	return models.DomainDeploymentTarget{ID: "target", Provider: "vercel", ProjectID: "prj_test", TokenEnv: "TEST_TOKEN", TenantIDs: []primitive.ObjectID{primitive.NewObjectID()}, BaseDomains: []string{"platform.example"}}
}

func TestMigrationValidationAndIdentity(t *testing.T) {
	target := migrationTarget()
	if err := validateTarget(target); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*models.DomainDeploymentTarget){
		func(v *models.DomainDeploymentTarget) { v.ID = "" },
		func(v *models.DomainDeploymentTarget) { v.Provider = "other" },
		func(v *models.DomainDeploymentTarget) { v.ProjectID = "other" },
		func(v *models.DomainDeploymentTarget) { v.TokenEnv = "" },
		func(v *models.DomainDeploymentTarget) { v.TenantIDs = nil },
		func(v *models.DomainDeploymentTarget) { v.BaseDomains = nil },
		func(v *models.DomainDeploymentTarget) { v.BaseDomains = []string{"UPPER.example"} },
		func(v *models.DomainDeploymentTarget) { v.BaseDomains = []string{"https://bad.example"} },
	} {
		invalid := target
		mutate(&invalid)
		if validateTarget(invalid) == nil {
			t.Fatalf("accepted invalid target: %+v", invalid)
		}
	}
	for _, values := range [][]string{{"only"}, {"", "reason"}, {"actor", "  "}, {strings.Repeat("x", 201), "reason"}, {"actor", strings.Repeat("x", 2001)}, {"a", "b", "c"}} {
		if _, _, err := operatorIdentity(values, "default", "reason"); err == nil {
			t.Fatalf("accepted identity %q", values)
		}
	}
	actor, reason, err := operatorIdentity(nil, "default", "default reason")
	if err != nil || actor != "default" || reason != "default reason" {
		t.Fatalf("default identity: %q %q %v", actor, reason, err)
	}
	actor, reason, err = operatorIdentity([]string{"operator", "reviewed"}, "default", "default reason")
	if err != nil || actor != "operator" || reason != "reviewed" {
		t.Fatalf("explicit identity: %q %q %v", actor, reason, err)
	}
	if !allowedTenant(target, target.TenantIDs[0]) || allowedTenant(target, primitive.NewObjectID()) {
		t.Fatal("tenant boundary was not enforced")
	}
	if _, err = Preflight(context.Background(), nil, MigrationInput{}); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("preflight identity: %v", err)
	}
	if _, err = Preflight(context.Background(), nil, MigrationInput{Operator: "actor", Reason: "review"}); err == nil || !strings.Contains(err.Error(), "Vercel") {
		t.Fatalf("preflight target: %v", err)
	}
	if err = Stage(context.Background(), nil, MigrationReport{}); err == nil || !strings.Contains(err.Error(), "conflict-free") {
		t.Fatalf("stage review guard: %v", err)
	}
	if err = Fence(context.Background(), nil, "target", RetirementEvidence{}); err == nil || !strings.Contains(err.Error(), "worker-drain") {
		t.Fatalf("fence evidence guard: %v", err)
	}
}

func TestMigrationReadinessAndRecoveryBoundaries(t *testing.T) {
	observation := models.DomainObservation{Status: models.DomainReady}
	d := models.ProjectDomain{Ownership: observation, ProviderOwnership: observation, DNS: observation, TLS: observation, Routing: observation, AttachmentProvenance: "adopted"}
	if !ready(d) {
		t.Fatal("fully observed adopted attachment should be ready")
	}
	for _, mutate := range []func(*models.ProjectDomain){
		func(v *models.ProjectDomain) { v.Ownership.Status = models.DomainPending },
		func(v *models.ProjectDomain) { v.ProviderOwnership.Status = models.DomainPending },
		func(v *models.ProjectDomain) { v.DNS.Status = models.DomainPending },
		func(v *models.ProjectDomain) { v.TLS.Status = models.DomainPending },
		func(v *models.ProjectDomain) { v.Routing.Status = models.DomainPending },
		func(v *models.ProjectDomain) { v.AttachmentProvenance = "" },
		func(v *models.ProjectDomain) { v.OperationState = "quarantined" },
		func(v *models.ProjectDomain) { v.OperationState = "reconciling" },
		func(v *models.ProjectDomain) { v.Status = "removing" },
	} {
		invalid := d
		mutate(&invalid)
		if ready(invalid) {
			t.Fatalf("accepted unsafe claim: %+v", invalid)
		}
	}
	now := time.Now().UTC()
	prior := models.ProjectDomain{ReservationExpiresAt: now}
	if !recoverable(prior, now) || recoverable(prior, now.Add(-time.Nanosecond)) {
		t.Fatal("recovery expiry boundary")
	}
	for _, mutate := range []func(*models.ProjectDomain){
		func(v *models.ProjectDomain) { v.Imported = true },
		func(v *models.ProjectDomain) { v.Status = "active" },
		func(v *models.ProjectDomain) { v.Ownership.Status = models.DomainReady },
		func(v *models.ProjectDomain) { v.OperationState = "quarantined" },
		func(v *models.ProjectDomain) { v.OperationState = "reconciling" },
	} {
		invalid := prior
		mutate(&invalid)
		if recoverable(invalid, now.Add(time.Hour)) {
			t.Fatalf("recoverable unsafe claim: %+v", invalid)
		}
	}
}

func TestFreshMigrationOwnership(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name                       string
		values                     []string
		lookupErr                  error
		proven, expired, wantReady bool
	}{
		{"exact TXT", []string{"other", "proof"}, nil, false, false, true},
		{"wrong TXT", []string{"prefix-proof"}, nil, false, false, false},
		{"lookup failed", []string{"proof"}, errors.New("DNS unavailable"), false, false, false},
		{"expired fresh claim", []string{"proof"}, nil, false, true, false},
		{"previously proven expired claim", []string{"proof"}, nil, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := models.ProjectDomain{ReservationExpiresAt: now.Add(time.Hour), Challenge: models.DomainDNSRecord{Name: "_proof.example", Value: "proof"}}
			if tc.expired {
				d.ReservationExpiresAt = now
			}
			if tc.proven {
				d.Ownership.Status = models.DomainReady
			}
			calls := 0
			dns := ownershipDNSFunc(func(ctx context.Context, name string) ([]string, error) {
				calls++
				if name != d.Challenge.Name {
					t.Fatalf("lookup %q", name)
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("lookup has no timeout")
				}
				return tc.values, tc.lookupErr
			})
			got := freshOwnership(context.Background(), dns, d, now)
			if (got.Status == models.DomainReady) != tc.wantReady || got.Source != "autotable.dns-txt" {
				t.Fatalf("observation: %+v", got)
			}
			if tc.expired && !tc.proven {
				if calls != 0 || got.ErrorCode != "migration_challenge_expired" {
					t.Fatalf("expired proof reached DNS: %+v calls=%d", got, calls)
				}
			} else if calls != 1 || got.CheckedAt.Before(now) {
				t.Fatalf("lookup count/time: %d %+v", calls, got)
			}
		})
	}
}

func TestCredentialSecurityHashIsStableAndInvalidatesSensitiveChanges(t *testing.T) {
	tenant, project, credential := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	c := models.ExternalAPICredential{ID: credential, TenantID: tenant, ProjectID: project, Name: "provider", EncryptedSecret: "encrypted-secret-marker", AllowedDomains: []string{"b.example", "a.example"}}
	grants := []models.ExternalAPICredentialGrant{{TenantID: tenant, ProjectID: project}, {TenantID: tenant, ProjectID: primitive.NewObjectID()}}
	before := digest(credentialSecurityState(c, grants))
	c.AllowedDomains = []string{"a.example", "b.example"}
	grants[0], grants[1] = grants[1], grants[0]
	if digest(credentialSecurityState(c, grants)) != before {
		t.Fatal("ordering changed security hash")
	}
	raw, _ := json.Marshal(credentialSecurityState(c, grants))
	if strings.Contains(string(raw), c.EncryptedSecret) {
		t.Fatal("security state leaked encrypted secret")
	}
	c.EncryptedSecret = "replacement"
	if digest(credentialSecurityState(c, grants)) == before {
		t.Fatal("secret rotation did not invalidate review")
	}
	c.EncryptedSecret = "encrypted-secret-marker"
	grants = grants[:1]
	if digest(credentialSecurityState(c, grants)) == before {
		t.Fatal("grant removal did not invalidate review")
	}
}

func TestReadMigrationSourcesNormalizesInventoryAndFindsConflicts(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("inventory and source hash", func(mt *mtest.T) {
		target := migrationTarget()
		tenant, project, schema, cred := target.TenantIDs[0], primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
		source := models.DomainLegacySource{TenantID: tenant, ProjectID: project, SchemaID: schema, SchemaNames: []string{"old", "", "domains", "old"}}
		container := models.ContainerModel{ID: schema, TenantID: &tenant, ProjectID: &project, SchemaName: "domains", Workflows: []models.DynamicWorkflow{{Name: "provider", Steps: []models.DynamicWorkflowStep{
			{Type: "group", ElseSteps: []models.DynamicWorkflowStep{{Type: "call_api", Config: map[string]interface{}{"url": "https://API.VERCEL.COM/v9/projects/prj_test/domains", "credentialId": cred.Hex()}}}},
			{Type: "call_api", Config: map[string]interface{}{"url": ":bad-url", "credentialId": cred.Hex()}},
		}}}}
		excluded := primitive.NewObjectID()
		rows := []interface{}{
			legacyRow{ID: primitive.NewObjectID(), Hostname: "slug.platform.example", Type: "platform-subdomain"},
			legacyRow{ID: primitive.NewObjectID(), Hostname: "WWW.Example.COM.", ProjectKey: "slug", IsPrimary: true, Status: "active"},
			legacyRow{ID: primitive.NewObjectID(), Hostname: "www.example.com", IsPrimary: true},
			legacyRow{ID: primitive.NewObjectID(), Hostname: "wrong.example.com", ProjectKey: "another"},
			legacyRow{ID: primitive.NewObjectID(), Hostname: "https://invalid.example"},
			legacyRow{ID: excluded, Hostname: "excluded.example.com"},
		}
		queue := func() {
			mt.AddMockResponses(migrationCursor(mt, "projects", models.Project{ID: project, TenantID: tenant, Slug: "slug"}), migrationCursor(mt, "tenants", bson.M{"_id": tenant}), migrationCursor(mt, "containers", container), migrationCursor(mt, "domains", rows...), migrationCursor(mt, "project_domain_migration_exclusions", bson.M{"recordId": excluded, "hostname": "excluded.example.com"}))
		}
		input := MigrationInput{Target: target, Sources: []models.DomainLegacySource{source, source, {TenantID: primitive.NewObjectID(), ProjectID: project, SchemaID: schema}}}
		queue()
		sources, domains, hash, conflicts, credentials, err := readSources(context.Background(), mt.DB, input)
		if err != nil {
			mt.Fatal(err)
		}
		if len(sources) != 1 || !reflect.DeepEqual(sources[0].SchemaNames, []string{"domains", "old"}) {
			mt.Fatalf("source aliases: %+v", sources)
		}
		if len(domains) != 2 || domains[0].Hostname != "www.example.com" || domains[0].LegacyStatus != "active" || !domains[0].IsPrimary {
			mt.Fatalf("domain intent: %+v", domains)
		}
		if len(conflicts) != 6 || !reflect.DeepEqual(credentials, []primitive.ObjectID{cred}) || len(hash) != 64 {
			mt.Fatalf("inventory conflicts=%v credentials=%v hash=%q", conflicts, credentials, hash)
		}
		commands := mt.GetAllStartedEvents()
		if got := commands[0].Command.Lookup("filter").Document().Lookup("tenantId").ObjectID(); got != tenant {
			mt.Fatalf("unscoped project query: %s", commands[0].Command)
		}
		if got := commands[3].Command.Lookup("limit").Int64(); got != 10001 {
			mt.Fatalf("unbounded inventory limit %d", got)
		}
		queue()
		_, _, again, _, _, err := readSources(context.Background(), mt.DB, input)
		if err != nil || again != hash {
			mt.Fatalf("unstable source hash: %q %q %v", hash, again, err)
		}
	})
	mt.Run("inactive and wrong ownership are conflicts", func(mt *mtest.T) {
		target := migrationTarget()
		tenant, project, schema := target.TenantIDs[0], primitive.NewObjectID(), primitive.NewObjectID()
		source := models.DomainLegacySource{TenantID: tenant, ProjectID: project, SchemaID: schema}
		mt.AddMockResponses(migrationCursor(mt, "projects"))
		_, domains, _, conflicts, _, err := readSources(context.Background(), mt.DB, MigrationInput{Target: target, Sources: []models.DomainLegacySource{source}})
		if err != nil || len(domains) != 0 || len(conflicts) != 1 || !strings.Contains(conflicts[0], "not active") {
			mt.Fatalf("inactive scope: %v %v", conflicts, err)
		}
		wrong := primitive.NewObjectID()
		mt.AddMockResponses(migrationCursor(mt, "projects", models.Project{}), migrationCursor(mt, "tenants", bson.M{}), migrationCursor(mt, "containers", models.ContainerModel{SchemaName: "domains", TenantID: &wrong}))
		_, _, _, conflicts, _, err = readSources(context.Background(), mt.DB, MigrationInput{Target: target, Sources: []models.DomainLegacySource{source}})
		if err != nil || len(conflicts) != 1 || !strings.Contains(conflicts[0], "ownership mismatch") {
			mt.Fatalf("ownership conflict: %v %v", conflicts, err)
		}
	})
}

func TestMigrationCredentialImpactIncludesNestedUsagesAndNeverSecrets(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("impact and core agree", func(mt *mtest.T) {
		id, tenant, project, shared, containerID := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
		credential := models.ExternalAPICredential{ID: id, Name: "Provider", TenantID: tenant, ProjectID: project, EncryptedSecret: "secret-must-not-appear"}
		grants := []models.ExternalAPICredentialGrant{{TenantID: tenant, ProjectID: shared}, {TenantID: tenant, ProjectID: project}}
		step := models.DynamicWorkflowStep{Name: "send", Type: "call_api", Config: map[string]interface{}{"credentialId": id.Hex()}}
		container := models.ContainerModel{ID: containerID, Workflows: []models.DynamicWorkflow{{Name: "sync", Steps: []models.DynamicWorkflowStep{{Type: "group", Steps: []models.DynamicWorkflowStep{step}, ElseSteps: []models.DynamicWorkflowStep{{Name: "ignore", Config: map[string]interface{}{"credentialId": primitive.NewObjectID().Hex()}}}}}}}}
		mt.AddMockResponses(migrationCursor(mt, "$cmd.listCollections", bson.M{"name": "containers"}), migrationCursor(mt, "external_api_credentials", credential), migrationCursor(mt, "external_api_credential_grants", grants[0], grants[1]), migrationCursor(mt, "containers", container))
		report, err := credentialImpact(context.Background(), mt.DB, []primitive.ObjectID{id})
		if err != nil {
			mt.Fatal(err)
		}
		if len(report.Credentials) != 1 {
			mt.Fatalf("rows: %+v", report)
		}
		row := report.Credentials[0]
		if row.ID != id || row.Name != credential.Name || len(row.ProjectIDs) != 2 || row.ProjectIDs[0].Hex() >= row.ProjectIDs[1].Hex() || !reflect.DeepEqual(row.Usages, []string{"containers/" + containerID.Hex() + "/sync/send"}) {
			mt.Fatalf("impact: %+v", row)
		}
		raw, _ := json.Marshal(report)
		if strings.Contains(string(raw), credential.EncryptedSecret) || strings.Contains(string(raw), "CoreHash") {
			mt.Fatalf("private state leaked: %s", raw)
		}
		mt.AddMockResponses(migrationCursor(mt, "external_api_credentials", credential), migrationCursor(mt, "external_api_credential_grants", grants[1], grants[0]))
		core, err := credentialCore(context.Background(), mt.DB, []primitive.ObjectID{id})
		if err != nil || core != report.CoreHash {
			mt.Fatalf("impact/core mismatch: %s %s %v", core, report.CoreHash, err)
		}
		mt.AddMockResponses(migrationCursor(mt, "$cmd.listCollections"), migrationCursor(mt, "external_api_credentials"))
		_, err = credentialImpact(context.Background(), mt.DB, []primitive.ObjectID{id})
		if err == nil || !strings.Contains(err.Error(), id.Hex()) {
			mt.Fatalf("missing reviewed credential: %v", err)
		}
	})
}

func TestMigrationUnboundInventoryFindsWritersAndSkipsBoundSources(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("nested and global writers", func(mt *mtest.T) {
		target := migrationTarget()
		tenant, project, bound, omitted := target.TenantIDs[0], primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
		writer := models.DynamicWorkflowStep{Type: "call_api", Config: map[string]interface{}{"url": "https://api.vercel.com/v10/projects/prj_test/domains"}}
		container := func(id primitive.ObjectID) models.ContainerModel {
			return models.ContainerModel{ID: id, Workflows: []models.DynamicWorkflow{{Steps: []models.DynamicWorkflowStep{{Type: "group", Steps: []models.DynamicWorkflowStep{writer}, ElseSteps: []models.DynamicWorkflowStep{{Type: "call_api", Config: map[string]interface{}{"url": "https://unrelated.example"}}}}}}}}
		}
		collection := utils.GetProjectCollectionName(tenant.Hex(), project.Hex(), "containers")
		mt.AddMockResponses(migrationCursor(mt, "projects", models.Project{ID: project, TenantID: tenant}), migrationCursor(mt, collection, container(bound), container(omitted)), migrationCursor(mt, "containers", container(omitted)))
		conflicts, err := unboundProviderSources(context.Background(), mt.DB, MigrationInput{Target: target, Sources: []models.DomainLegacySource{{TenantID: tenant, ProjectID: project, SchemaID: bound}}})
		if err != nil || len(conflicts) != 2 || !strings.Contains(conflicts[0], collection+"/"+omitted.Hex()) || !strings.Contains(conflicts[1], "containers/"+omitted.Hex()) {
			mt.Fatalf("unbound writers: %v %v", conflicts, err)
		}
		if got := mt.GetAllStartedEvents()[1].Command.Lookup("find").StringValue(); got != collection {
			mt.Fatalf("inventory collection: %s", got)
		}
	})
}

func TestMigrationPreflightBindsSourceCredentialAndReservationReview(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("credential and claim conflicts", func(mt *mtest.T) {
		target := migrationTarget()
		tenant, project, schema, record, cred := target.TenantIDs[0], primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
		input := MigrationInput{Target: target, Operator: "operator", Reason: "review migration", Sources: []models.DomainLegacySource{{TenantID: tenant, ProjectID: project, SchemaID: schema}}, CredentialIDs: []primitive.ObjectID{cred}}
		container := models.ContainerModel{ID: schema, SchemaName: "domains", Workflows: []models.DynamicWorkflow{{Steps: []models.DynamicWorkflowStep{{Type: "call_api", Config: map[string]interface{}{"url": "https://api.vercel.com/v10/projects/prj_test/domains", "credentialId": cred.Hex()}}}}}}
		mt.AddMockResponses(
			migrationCursor(mt, "projects", models.Project{ID: project, TenantID: tenant, Slug: "slug"}), migrationCursor(mt, "tenants", bson.M{}), migrationCursor(mt, "containers", container), migrationCursor(mt, "domains", legacyRow{ID: record, Hostname: "customer.example.com"}), migrationCursor(mt, "project_domain_migration_exclusions"),
			migrationCursor(mt, "projects"), migrationCursor(mt, "containers"),
			migrationCursor(mt, "$cmd.listCollections"), migrationCursor(mt, "external_api_credentials", models.ExternalAPICredential{ID: cred, Name: "provider"}), migrationCursor(mt, "external_api_credential_grants"),
			migrationCursor(mt, "project_domain_authorities", models.DomainAuthority{ID: target.ID, Mode: "native", BindingHash: models.DomainTargetBinding(target)}),
			migrationCount(mt, "project_domains", models.MaxProjectDomainAliases), migrationCursor(mt, "project_domains", models.ProjectDomain{Hostname: "customer.example.com"}),
			migrationCursor(mt, "project_domain_authorities", models.DomainAuthority{ID: "other"}), migrationCursor(mt, "project_domain_authorities", models.DomainAuthority{ID: "other"}),
		)
		report, err := Preflight(context.Background(), mt.DB, input)
		if err != nil {
			mt.Fatal(err)
		}
		if len(report.Domains) != 1 || report.Domains[0].RecordID != record || len(report.Hash) != 64 || len(report.SourceHash) != 64 || len(report.Conflicts) != 4 {
			mt.Fatalf("review report: %+v", report)
		}
		joined := strings.Join(report.Conflicts, "\n")
		for _, expected := range []string{"passed staging", "already reserved", "another target", "another authority"} {
			if !strings.Contains(joined, expected) {
				mt.Fatalf("missing %q in %v", expected, report.Conflicts)
			}
		}
		if report.Hash != digest([]interface{}{report.Input, report.SourceHash, report.Domains, report.CredentialImpact.Hash}) {
			mt.Fatal("report hash does not bind reviewed content")
		}
	})
	mt.Run("empty reviewed source is stable", func(mt *mtest.T) {
		input := MigrationInput{Target: migrationTarget(), Operator: "operator", Reason: "review"}
		mt.AddMockResponses(migrationCursor(mt, "projects"), migrationCursor(mt, "containers"), migrationCursor(mt, "$cmd.listCollections"), migrationCursor(mt, "project_domain_authorities"))
		report, err := Preflight(context.Background(), mt.DB, input)
		if err != nil || len(report.Conflicts) != 0 || len(report.Domains) != 0 || len(report.Hash) != 64 {
			mt.Fatalf("empty preflight: %+v %v", report, err)
		}
	})
}

func TestMigrationStatusPaginationAndOperationEvidence(t *testing.T) {
	for _, options := range [][]StatusOptions{{{Page: -1}}, {{Limit: 501}}, {{Page: 1000001}}, {{}, {}}} {
		if _, err := Status(context.Background(), nil, "target", options...); err == nil {
			t.Fatalf("accepted unbounded options: %+v", options)
		}
	}
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, history := range []bool{false, true} {
		name := "outstanding"
		if history {
			name = "history"
		}
		mt.Run(name, func(mt *mtest.T) {
			domainID, nativeID, legacyID := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
			mt.AddMockResponses(migrationCursor(mt, "project_domain_authorities", models.DomainAuthority{ID: "target", Mode: "fenced"}), migrationCount(mt, "project_domains", 5), migrationCursor(mt, "project_domains", models.ProjectDomain{ID: domainID, Hostname: "customer.example"}), migrationCount(mt, "project_domain_operations", 1), migrationCursor(mt, "project_domain_operations", models.DomainOperation{ID: nativeID, DomainID: domainID, Version: 9, Kind: "attach", Outcome: "ambiguous"}), migrationCount(mt, "project_domain_legacy_operations", 1), migrationCursor(mt, "project_domain_legacy_operations", models.DomainLegacyOperation{ID: legacyID, Generation: 3, Method: "POST", Outcome: "dispatched"}))
			result, err := Status(context.Background(), mt.DB, "target", StatusOptions{Page: 2, Limit: 2, IncludeHistory: history})
			if err != nil {
				mt.Fatal(err)
			}
			if !result.HasMore || result.DomainTotal != 5 || result.NativeOperationTotal != 1 || result.LegacyOperationTotal != 1 || len(result.Operations) != 2 || result.Operations[0].Generation != 9 || result.Operations[0].Legacy || !result.Operations[1].Legacy || result.Operations[1].ID != legacyID {
				mt.Fatalf("operator evidence: %+v", result)
			}
			for _, command := range mt.GetAllStartedEvents() {
				if command.CommandName != "find" {
					continue
				}
				collection := command.Command.Lookup("find").StringValue()
				if collection == "project_domain_authorities" {
					continue
				}
				if command.Command.Lookup("skip").Int64() != 2 || command.Command.Lookup("limit").Int64() != 2 {
					mt.Fatalf("unbounded page: %s", command.Command)
				}
				if collection != "project_domains" {
					filter := command.Command.Lookup("filter").Document()
					if filter.Lookup("targetId").StringValue() != "target" || (filter.Lookup("outcome").Type != 0) == history {
						mt.Fatalf("operation visibility filter: %s", filter)
					}
				}
			}
		})
	}
}

func TestLoadMigrationTargetRejectsBindingDrift(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("snapshot binding", func(mt *mtest.T) {
		target := migrationTarget()
		for _, binding := range []string{models.DomainTargetBinding(target), "changed"} {
			mt.AddMockResponses(migrationCursor(mt, "project_domain_migration_targets", bson.M{"target": target}), migrationCursor(mt, "project_domain_authorities", models.DomainAuthority{BindingHash: binding}))
			got, err := LoadTarget(context.Background(), mt.DB, target.ID)
			if binding == "changed" {
				if !errors.Is(err, repositories.ErrDomainAuthority) {
					mt.Fatalf("drift accepted: %v", err)
				}
			} else if err != nil || got.ID != target.ID {
				mt.Fatalf("bound snapshot: %+v %v", got, err)
			}
		}
		mt.AddMockResponses(migrationCursor(mt, "project_domain_migration_targets"))
		if _, err := LoadTarget(context.Background(), mt.DB, target.ID); !errors.Is(err, mongo.ErrNoDocuments) {
			mt.Fatalf("missing snapshot: %v", err)
		}
	})
}

func TestMigrationOutboxAuthorityCoversRenamesCredentialsAndCronBranches(t *testing.T) {
	target := migrationTarget()
	tenant, project, schema, credential := target.TenantIDs[0], primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	authority := models.DomainAuthority{ProviderTargetKey: "vercel:" + target.ProjectID, CredentialIDs: []primitive.ObjectID{credential}, Sources: []models.DomainLegacySource{{TenantID: tenant, ProjectID: project, SchemaID: schema, SchemaNames: []string{"before_rename", "domains"}}}}
	base := models.DynamicOutboxEvent{TenantID: tenant.Hex(), ProjectID: project.Hex(), SchemaName: "before_rename"}
	provider := models.DynamicWorkflowStep{Type: "call_api", Config: map[string]interface{}{"url": "https://api.vercel.com/v10/projects/prj_test/domains"}}
	for _, tc := range []struct {
		name   string
		mutate func(*models.DynamicOutboxEvent)
		want   bool
	}{
		{"renamed source", func(*models.DynamicOutboxEvent) {}, true},
		{"explicit source ID", func(e *models.DynamicOutboxEvent) { e.SchemaName = "unknown"; e.Payload.SourceContainerID = schema }, true},
		{"wrong explicit ID cannot fallback to name", func(e *models.DynamicOutboxEvent) { e.Payload.SourceContainerID = primitive.NewObjectID() }, false},
		{"wrong project", func(e *models.DynamicOutboxEvent) { e.ProjectID = primitive.NewObjectID().Hex() }, false},
		{"nested credential", func(e *models.DynamicOutboxEvent) {
			e.SchemaName = "other"
			e.Payload.Branches = []models.WorkflowBranch{{Steps: []models.DynamicWorkflowStep{{Type: "custom", Config: map[string]interface{}{"credentialId": credential.Hex()}}}}}
		}, true},
		{"provider project", func(e *models.DynamicOutboxEvent) {
			e.SchemaName = "other"
			e.Payload.StepType = provider.Type
			e.Payload.Config = provider.Config
		}, true},
		{"cron snapshot", func(e *models.DynamicOutboxEvent) {
			e.SchemaName = "other"
			e.Payload.CronWorkflow = &models.DynamicWorkflow{Steps: []models.DynamicWorkflowStep{provider}}
		}, true},
		{"cron snapshots", func(e *models.DynamicOutboxEvent) {
			e.SchemaName = "other"
			e.Payload.CronWorkflows = []models.DynamicWorkflow{{Steps: []models.DynamicWorkflowStep{provider}}}
		}, true},
		{"ambiguous provider same tenant", func(e *models.DynamicOutboxEvent) {
			e.SchemaName = "other"
			e.Payload.StepType = "call_api"
			e.Payload.Config = map[string]interface{}{"url": "https://api.vercel.com/v9/projects/{{project}}/domains"}
		}, true},
		{"unrelated provider", func(e *models.DynamicOutboxEvent) {
			e.SchemaName = "other"
			e.Payload.StepType = "call_api"
			e.Payload.Config = map[string]interface{}{"url": "https://api.vercel.com/v10/projects/prj_other/domains", "method": "POST"}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := base
			tc.mutate(&event)
			if got := legacyOutboxBelongsToAuthority(event, authority); got != tc.want {
				t.Fatalf("authority ownership=%v want %v event=%+v", got, tc.want, event)
			}
		})
	}
}

type migrationObservationProvider struct {
	t       testing.TB
	inspect func(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error)
}

func (p migrationObservationProvider) Inspect(ctx context.Context, target models.DomainDeploymentTarget, host string) (models.ProviderDomainState, error) {
	return p.inspect(ctx, target, host)
}
func (p migrationObservationProvider) Attach(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error) {
	p.t.Fatal("observation invoked Attach")
	return models.ProviderDomainState{}, nil
}
func (p migrationObservationProvider) Verify(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error) {
	p.t.Fatal("observation invoked Verify")
	return models.ProviderDomainState{}, nil
}
func (p migrationObservationProvider) Detach(context.Context, models.DomainDeploymentTarget, string) error {
	p.t.Fatal("observation invoked Detach")
	return nil
}

func migrationLock(mt *mtest.T, authority models.DomainAuthority) bson.D {
	return mtest.CreateSuccessResponse(bson.E{Key: "value", Value: migrationDoc(mt, authority)})
}
func migrationWrite() bson.D {
	return mtest.CreateSuccessResponse(bson.E{Key: "n", Value: int32(1)}, bson.E{Key: "nModified", Value: int32(1)})
}

func TestMigrationStagedReconciliationObservesAndAdoptsWithoutProviderWrites(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, attached := range []bool{true, false} {
		name := "attached"
		if !attached {
			name = "detached"
		}
		mt.Run(name, func(mt *mtest.T) {
			target := migrationTarget()
			tenant, project, schema, record, domainID := target.TenantIDs[0], primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
			authority := models.DomainAuthority{ID: target.ID, Mode: "staged", Generation: 3, BindingHash: models.DomainTargetBinding(target), Sources: []models.DomainLegacySource{{TenantID: tenant, ProjectID: project, SchemaID: schema}}}
			domain := models.ProjectDomain{ID: domainID, TenantID: tenant, ProjectID: project, Hostname: "customer.example.com", Version: 4, Imported: true, MigrationSourceID: schema, MigrationRecordID: record, ReservationExpiresAt: time.Now().Add(time.Hour), Challenge: models.DomainDNSRecord{Name: "_proof.customer.example.com", Value: "fresh-proof"}}
			mt.AddMockResponses(migrationCursor(mt, "project_domain_authorities", authority), migrationLock(mt, authority), migrationWrite(), mtest.CreateSuccessResponse(),
				migrationCursor(mt, "projects", models.Project{ID: project, TenantID: tenant, Slug: "slug"}), migrationCursor(mt, "tenants", bson.M{}), migrationCursor(mt, "containers", models.ContainerModel{ID: schema, SchemaName: "domains"}), migrationCursor(mt, "domains", legacyRow{ID: record, Hostname: domain.Hostname, IsPrimary: true}), migrationCursor(mt, "project_domain_migration_exclusions"), migrationCursor(mt, "project_domains", domain), migrationCount(mt, "project_domain_operations", 0), migrationCursor(mt, "projects", models.Project{ID: project, TenantID: tenant}), migrationCursor(mt, "tenants", bson.M{}))
			calls := 0
			provider := migrationObservationProvider{t: mt, inspect: func(_ context.Context, gotTarget models.DomainDeploymentTarget, host string) (models.ProviderDomainState, error) {
				calls++
				if host != domain.Hostname || gotTarget.ID != target.ID {
					mt.Fatalf("wrong provider observation %s %s", gotTarget.ID, host)
				}
				for _, event := range mt.GetAllStartedEvents() {
					if event.CommandName == "update" && event.Command.Lookup("update").StringValue() == "project_domain_authorities" {
						updates := event.Command.Lookup("updates").Array()
						values, _ := updates.Values()
						authority.ReconcileRunID = values[0].Document().Lookup("u").Document().Lookup("$set").Document().Lookup("reconcileRunId").ObjectID()
						break
					}
				}
				if authority.ReconcileRunID.IsZero() {
					mt.Fatal("reconciliation has no fenced run identity")
				}
				mt.AddMockResponses(migrationLock(mt, authority), migrationCount(mt, "project_domain_operations", 0), migrationWrite(), migrationWrite(), migrationWrite(), mtest.CreateSuccessResponse(), migrationWrite())
				obs := models.DomainObservation{Status: models.DomainReady}
				return models.ProviderDomainState{Attached: attached, Ownership: obs, DNS: obs, TLS: obs, Routing: obs}, nil
			}}
			dns := ownershipDNSFunc(func(_ context.Context, name string) ([]string, error) {
				if name != domain.Challenge.Name {
					mt.Fatalf("wrong proof lookup %s", name)
				}
				return []string{"fresh-proof"}, nil
			})
			if err := Reconcile(context.Background(), mt.DB, target, provider, dns, false, "operator", "observe"); err != nil {
				mt.Fatal(err)
			}
			if calls != 1 {
				mt.Fatalf("provider inspect calls %d", calls)
			}
			found := false
			for _, event := range mt.GetAllStartedEvents() {
				if event.CommandName != "update" || event.Command.Lookup("update").StringValue() != "project_domains" {
					continue
				}
				values, _ := event.Command.Lookup("updates").Array().Values()
				update := values[0].Document()
				set := update.Lookup("u").Document().Lookup("$set").Document()
				if update.Lookup("q").Document().Lookup("version").Int64() != domain.Version || set.Lookup("reconciledGeneration").Int64() != 0 || !set.Lookup("migrationPrimary").Boolean() {
					mt.Fatalf("observation lost claim/run fence: %s", update)
				}
				if attached {
					if set.Lookup("attachmentProvenance").StringValue() != "adopted" {
						mt.Fatalf("attachment was not adopted: %s", set)
					}
				} else {
					if set.Lookup("routingStatus").Document().Lookup("status").StringValue() != string(models.DomainPending) {
						mt.Fatalf("detached route marked ready: %s", set)
					}
				}
				found = true
			}
			if !found {
				mt.Fatal("claim observation was not persisted")
			}
		})
	}
}

var _ services.DomainProvider = migrationObservationProvider{}

func TestMigrationFenceRetiresCredentialAndPreservesAttemptedOutboxEvidence(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("close admission before credential retirement", func(mt *mtest.T) {
		target := migrationTarget()
		tenant, project, schema, credentialID := target.TenantIDs[0], primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
		authority := models.DomainAuthority{ID: target.ID, BindingHash: models.DomainTargetBinding(target), Mode: "staged", Generation: 7, CredentialIDs: []primitive.ObjectID{credentialID}, Sources: []models.DomainLegacySource{{TenantID: tenant, ProjectID: project, SchemaID: schema, SchemaNames: []string{"domains"}}}}
		credential := models.ExternalAPICredential{ID: credentialID, Name: "provider", EncryptedSecret: "opaque"}
		core := digest([]interface{}{credentialSecurityState(credential, nil)})
		impact := CredentialImpactReport{CoreHash: core, Credentials: []CredentialImpactRow{{ID: credentialID, Name: credential.Name, ProjectIDs: []primitive.ObjectID{}, Usages: []string{}}}}
		impact.Hash = digest([]interface{}{impact.CoreHash, impact.Credentials})
		evidence := RetirementEvidence{Operator: "operator", Reason: "retire upstream token", ImpactHash: impact.Hash, ProviderRevocationReference: "ticket-revoked", DeploymentDrainReference: "deployment-drained", OtherWorkloadsSeparated: true}
		attempted := models.DynamicOutboxEvent{ID: primitive.NewObjectID(), TenantID: tenant.Hex(), ProjectID: project.Hex(), SchemaName: "domains", Status: "processing", Attempts: 1, Payload: models.DynamicOutboxPayload{SourceContainerID: schema, Record: map[string]interface{}{"hostname": "customer.example.com"}}}
		pending := attempted
		pending.ID = primitive.NewObjectID()
		pending.Status = "pending"
		pending.Attempts = 0
		unrelated := attempted
		unrelated.ID = primitive.NewObjectID()
		unrelated.ProjectID = primitive.NewObjectID().Hex()
		draining := authority
		draining.Mode = "draining"
		draining.Generation++
		mt.AddMockResponses(migrationCursor(mt, "project_domain_authorities", authority), migrationCursor(mt, "project_domain_authorities", authority), migrationCursor(mt, "$cmd.listCollections"), migrationCursor(mt, "external_api_credentials", credential), migrationCursor(mt, "external_api_credential_grants"),
			migrationLock(mt, authority), migrationWrite(), mtest.CreateSuccessResponse(),
			migrationLock(mt, draining), migrationCursor(mt, "external_api_credentials", credential), migrationCursor(mt, "external_api_credential_grants"), migrationWrite(), migrationWrite(), migrationWrite(),
			migrationCursor(mt, "dynamic_outbox", attempted, pending, unrelated), migrationWrite(), migrationWrite(), migrationWrite(), migrationWrite(), migrationWrite(), mtest.CreateSuccessResponse())
		if err := Fence(context.Background(), mt.DB, target.ID, evidence); err != nil {
			mt.Fatal(err)
		}
		var admissionClosed, retired, ledger, quarantined, commits int
		for i, event := range mt.GetAllStartedEvents() {
			if event.CommandName == "commitTransaction" {
				commits++
				continue
			}
			if event.CommandName != "update" {
				continue
			}
			values, _ := event.Command.Lookup("updates").Array().Values()
			update := values[0].Document()
			collection := event.Command.Lookup("update").StringValue()
			switch collection {
			case "project_domain_authorities":
				mode := update.Lookup("u").Document().Lookup("$set").Document().Lookup("mode").StringValue()
				if mode == "draining" {
					admissionClosed = i
				}
				if mode == "fenced" {
					set := update.Lookup("u").Document().Lookup("$set").Document()
					if !set.Lookup("credentialsRetired").Boolean() || set.Lookup("providerRevocationReference").StringValue() != evidence.ProviderRevocationReference {
						mt.Fatalf("missing retirement evidence: %s", set)
					}
				}
			case "external_api_credentials":
				retired = i
			case "project_domain_legacy_operations":
				ledger++
				op := update.Lookup("u").Document().Lookup("$setOnInsert").Document()
				if op.Lookup("_id").ObjectID() != attempted.ID || op.Lookup("generation").Int64() != draining.Generation || op.Lookup("outcome").StringValue() != "ambiguous" {
					mt.Fatalf("inexact attempted-operation ledger: %s", op)
				}
			case "dynamic_outbox":
				quarantined++
				if update.Lookup("q").Document().Lookup("_id").ObjectID() == unrelated.ID {
					mt.Fatal("unrelated outbox writer fenced")
				}
				if update.Lookup("u").Document().Lookup("$set").Document().Lookup("status").StringValue() != "domain_fenced" {
					mt.Fatalf("outbox did not stop admission: %s", update)
				}
			}
		}
		if admissionClosed == 0 || retired <= admissionClosed || commits != 2 || ledger != 1 || quarantined != 2 {
			mt.Fatalf("fence ordering/evidence closed=%d retired=%d commits=%d ledger=%d jobs=%d", admissionClosed, retired, commits, ledger, quarantined)
		}
	})
}

func TestMigrationTerminalEvidenceSettlesExactOperationsAndInvalidatesFinalReadiness(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, legacy := range []bool{false, true} {
		name := "native"
		if legacy {
			name = "legacy"
		}
		mt.Run(name, func(mt *mtest.T) {
			domainID, operationID := primitive.NewObjectID(), primitive.NewObjectID()
			entry := TerminalOperation{ID: operationID, Generation: 3, Kind: "attach", Outcome: "applied"}
			evidence := TerminalEvidence{Operator: "operator", Reason: "reviewed provider completion", Kind: "provider-terminal", Reference: "provider-completion-123", Legacy: legacy, DomainID: domainID, Operations: []TerminalOperation{entry}}
			collection := "project_domain_operations"
			if legacy {
				collection = "project_domain_legacy_operations"
			}
			mt.AddMockResponses(migrationLock(mt, models.DomainAuthority{ID: "target", Mode: "fenced", BindingHash: "binding"}), migrationCursor(mt, collection, bson.M{"outcome": "ambiguous", "hostname": "customer.example.com"}))
			if !legacy {
				mt.AddMockResponses(migrationCursor(mt, "project_domains", models.ProjectDomain{ID: domainID}))
			}
			mt.AddMockResponses(migrationWrite())
			if !legacy {
				mt.AddMockResponses(migrationWrite())
			}
			mt.AddMockResponses(migrationWrite(), migrationWrite(), mtest.CreateSuccessResponse())
			if err := ResolveTerminalEvidence(context.Background(), mt.DB, "target", evidence); err != nil {
				mt.Fatal(err)
			}
			settled, invalidated := false, false
			for _, event := range mt.GetAllStartedEvents() {
				if event.CommandName != "update" {
					continue
				}
				values, _ := event.Command.Lookup("updates").Array().Values()
				update := values[0].Document()
				set := update.Lookup("u").Document().Lookup("$set").Document()
				if event.Command.Lookup("update").StringValue() == collection {
					settled = true
					q := update.Lookup("q").Document()
					key := "version"
					if legacy {
						key = "generation"
					}
					if q.Lookup("_id").ObjectID() != operationID || q.Lookup(key).Int64() != entry.Generation || set.Lookup("outcome").StringValue() != "operator_applied" || set.Lookup("terminalEvidence").StringValue() != evidence.Reference {
						mt.Fatalf("operation evidence lost exact identity: %s", update)
					}
				}
				if event.Command.Lookup("update").StringValue() == "project_domain_authorities" {
					invalidated = set.Lookup("finalGeneration").Int32() == 0
				}
			}
			if !settled || !invalidated {
				mt.Fatalf("settled=%v final-readiness-invalidated=%v", settled, invalidated)
			}
		})
	}
}
