//go:build integration

package services

import (
	"context"
	"errors"
	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
	"testing"
)

func TestDomainLegacyWorkflowFencePreventsProviderDispatchAfterRenameOrCopy(t *testing.T) {
	f := testmongo.New(t)
	r := repositories.NewProjectDomainRepository(f.DB)
	previous := repositories.ConfiguredDomainAuthorityRepository()
	repositories.ConfigureDomainAuthorityRepository(r)
	t.Cleanup(func() { repositories.ConfigureDomainAuthorityRepository(previous) })
	tenant, project, schema, credential := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	_, _ = f.DB.Collection("project_domain_authorities").InsertOne(f.Ctx, models.DomainAuthority{ID: "website", BindingHash: "fixture", Mode: "native", Generation: 2, Sources: []models.DomainLegacySource{{TenantID: tenant, ProjectID: project, SchemaID: schema, SchemaName: "domains", SchemaNames: []string{"domains"}}}, CredentialIDs: []primitive.ObjectID{credential}})
	calls := 0
	service := &DynamicService{workflowHTTPTransport: workflowHTTPAuditTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return workflowHTTPAuditResponse(req, 200, "{}"), nil
	})}
	step := workflowHTTPAuditStep(map[string]interface{}{"url": "https://8.8.8.8/domains", "method": "DELETE", "credentialId": credential.Hex()})
	for _, payload := range []workflowExecutionPayload{{TenantID: tenant.Hex(), ProjectID: project.Hex(), SchemaName: "renamed", Container: &models.ContainerModel{ID: schema}}, {TenantID: tenant.Hex(), ProjectID: primitive.NewObjectID().Hex(), SchemaName: "copied"}, {TenantID: tenant.Hex(), ProjectID: project.Hex(), SchemaName: "domains"}} {
		if _, err := service.workflowCallAPI(context.Background(), step, payload); !errors.Is(err, repositories.ErrDomainAuthority) {
			t.Fatalf("legacy provider mutation was admitted: %v", err)
		}
	}
	if calls != 0 {
		t.Fatalf("fenced HTTP calls=%d", calls)
	}
}

func TestDomainLegacyRawCopiedProviderRequestCannotBypassNativeAuthority(t *testing.T) {
	// Swap the global resolver before Mongo starts background connections that read it.
	workflowHTTPAuditUseDNS(t, [4]byte{8, 8, 8, 8})
	f := testmongo.New(t)
	r := repositories.NewProjectDomainRepository(f.DB)
	previous := repositories.ConfiguredDomainAuthorityRepository()
	repositories.ConfigureDomainAuthorityRepository(r)
	t.Cleanup(func() { repositories.ConfigureDomainAuthorityRepository(previous) })
	_, err := f.DB.Collection("project_domain_authorities").InsertOne(f.Ctx, models.DomainAuthority{ID: "website", ProviderTargetKey: "vercel:prj_fixture", BindingHash: "fixture", Mode: "native", Generation: 2})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	service := workflowHTTPAuditUseTransport(t, workflowHTTPAuditTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return workflowHTTPAuditResponse(req, 200, "{}"), nil
	}))
	payload := workflowExecutionPayload{TenantID: primitive.NewObjectID().Hex(), ProjectID: primitive.NewObjectID().Hex(), SchemaName: "business", Container: &models.ContainerModel{ID: primitive.NewObjectID()}}
	for _, raw := range []string{"https://api.vercel.com/v9/projects/prj_fixture/domains/example.com", "https://api.vercel.com/v9/projects/named-project/domains/example.com", "https://api.vercel.com/v6/domains/example.com"} {
		step := workflowHTTPAuditStep(map[string]interface{}{"url": raw, "method": "DELETE", "headers": map[string]interface{}{"Authorization": "Bearer copied-inline-fixture-key"}})
		if _, err := service.workflowCallAPI(f.Ctx, step, payload); !errors.Is(err, repositories.ErrDomainAuthority) {
			t.Fatalf("unbound/copy provider request escaped fence: %v", err)
		}
	}
	if calls != 0 {
		t.Fatal("copied inline credential reached provider transport")
	}
	step := workflowHTTPAuditStep(map[string]interface{}{"url": "https://api.vercel.com/v9/projects/prj_unrelated/domains/free.example.com", "method": "DELETE"})
	if _, err := service.workflowCallAPI(f.Ctx, step, payload); err != nil {
		t.Fatalf("unrelated explicit provider target was fenced: %v", err)
	}
	if calls != 1 {
		t.Fatalf("unrelated dispatches=%d", calls)
	}
}
