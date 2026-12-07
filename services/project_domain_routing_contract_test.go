package services

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

func routingContractCursor(mt *mtest.T, collection string, rows ...interface{}) bson.D {
	mt.Helper()
	docs := make([]bson.D, len(rows))
	for i, row := range rows {
		raw, err := bson.Marshal(row)
		if err != nil {
			mt.Fatal(err)
		}
		if err = bson.Unmarshal(raw, &docs[i]); err != nil {
			mt.Fatal(err)
		}
	}
	return mtest.CreateCursorResponse(0, mt.DB.Name()+"."+collection, mtest.FirstBatch, docs...)
}

func routingContractSetup(mt *mtest.T) (*DomainRoutingService, models.DomainRuntimePrincipal, models.Project, []bson.D) {
	tenantID, projectID, domainID := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	target := models.DomainDeploymentTarget{ID: "contract-target", ProjectID: "prj_contract", TenantIDs: []primitive.ObjectID{tenantID}, BaseDomains: []string{"platform.example.test"}}
	config := models.ProjectDomainConfig{Enabled: true, Targets: []models.DomainDeploymentTarget{target}, RuntimeCredentials: []models.DomainRuntimeCredential{{TenantID: tenantID, TargetID: target.ID}}}
	principal := models.DomainRuntimePrincipal{TenantID: tenantID, TargetID: target.ID}
	project := models.Project{ID: projectID, TenantID: tenantID, Slug: "store", IsActive: true, PrimaryDomainID: domainID, DomainVersion: 7}
	service := NewDomainRoutingService(repositories.NewProjectDomainRepository(mt.DB), config)
	responses := []bson.D{
		routingContractCursor(mt, "project_domain_authorities", bson.M{"_id": target.ID, "mode": "native", "bindingHash": models.DomainTargetBinding(target)}),
		routingContractCursor(mt, "project_domains", models.ProjectDomain{ID: domainID, ProjectID: projectID, TenantID: tenantID, Hostname: "shop.example.test"}),
		routingContractCursor(mt, "projects", project),
		routingContractCursor(mt, "tenants", models.Tenant{ID: tenantID, Slug: "acme", IsActive: true}),
		routingContractCursor(mt, "project_domains", bson.M{"_id": domainID, "hostname": "shop.example.test"}, bson.M{"_id": primitive.NewObjectID(), "hostname": "alias.example.test"}),
	}
	return service, principal, project, responses
}

func TestDomainRoutingContractScopesEveryAuthorizationRead(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("custom hostname uses current authority and exact tenant ownership", func(mt *mtest.T) {
		service, principal, project, responses := routingContractSetup(mt)
		mt.AddMockResponses(responses...)
		result, err := service.ResolveDomainRouting(context.Background(), principal, "SHOP.example.test")
		if err != nil {
			mt.Fatal(err)
		}
		if result.TenantID != principal.TenantID || result.ProjectID != project.ID || result.TenantSlug != "acme" || result.ProjectSlug != "store" || result.Hostname != "shop.example.test" || result.PrimaryHostname != "shop.example.test" || result.Version != 7 {
			mt.Fatalf("routing identity changed: %+v", result)
		}
		if !reflect.DeepEqual(result.ActiveHostnames, []string{"shop.example.test", "alias.example.test"}) || !reflect.DeepEqual(result.PlatformHostnames, []string{"store.platform.example.test"}) {
			mt.Fatalf("routing aliases lost: %+v", result)
		}
		events := mt.GetAllStartedEvents()
		if len(events) != 5 {
			mt.Fatalf("expected five ownership reads, got %d", len(events))
		}
		for _, event := range events[:4] {
			if event.Command.Lookup("readConcern").Document().Lookup("level").StringValue() != "linearizable" {
				mt.Fatalf("authorization read can use stale data: %s", event.Command)
			}
		}
		var claim, projectFilter, tenantFilter, aliases bson.M
		for i, out := range []*bson.M{&claim, &projectFilter, &tenantFilter, &aliases} {
			if err := bson.Unmarshal(events[i+1].Command.Lookup("filter").Document(), out); err != nil {
				mt.Fatal(err)
			}
		}
		if claim["hostname"] != "shop.example.test" || claim["tenantId"] != principal.TenantID || claim["deploymentTargetId"] != principal.TargetID || claim["status"] != "active" {
			mt.Fatalf("claim authority is not scoped: %v", claim)
		}
		for _, field := range []string{"ownershipStatus.status", "providerOwnershipStatus.status", "dnsStatus.status", "tlsStatus.status", "routingStatus.status"} {
			if claim[field] != string(models.DomainReady) {
				mt.Fatalf("missing readiness requirement %s: %v", field, claim)
			}
		}
		if projectFilter["_id"] != project.ID || projectFilter["tenantId"] != principal.TenantID || projectFilter["isActive"] != true || tenantFilter["_id"] != principal.TenantID || tenantFilter["isActive"] != true || aliases["tenantId"] != principal.TenantID || aliases["projectId"] != project.ID || aliases["deploymentTargetId"] != principal.TargetID {
			mt.Fatalf("project, tenant or alias ownership missing: %v %v %v", projectFilter, tenantFilter, aliases)
		}
	})
	mt.Run("platform slug must have one current project", func(mt *mtest.T) {
		service, principal, project, responses := routingContractSetup(mt)
		mt.AddMockResponses(responses[0], responses[2], routingContractCursor(mt, "projects", bson.M{"n": 1}), responses[3], responses[4])
		result, err := service.ResolveDomainRouting(context.Background(), principal, "store.platform.example.test")
		if err != nil || result.Hostname != "store.platform.example.test" || result.ProjectID != project.ID {
			mt.Fatalf("platform route: %+v %v", result, err)
		}
		if mt.GetAllStartedEvents()[2].Command.Lookup("aggregate").StringValue() != "projects" {
			mt.Fatal("platform route did not check project ambiguity")
		}
	})
}

func TestDomainRoutingContractFailsClosedOnUnavailableOwnership(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for stage, collection := range []string{"project_domain_authorities", "project_domains", "projects", "tenants", "project_domains"} {
		mt.Run(collection+string(rune('0'+stage)), func(mt *mtest.T) {
			service, principal, _, responses := routingContractSetup(mt)
			responses[stage] = mtest.CreateCommandErrorResponse(mtest.CommandError{Code: 13, Message: "ownership read denied"})
			mt.AddMockResponses(responses[:stage+1]...)
			result, err := service.ResolveDomainRouting(context.Background(), principal, "shop.example.test")
			var commandError mongo.CommandError
			if result != nil || !errors.As(err, &commandError) || commandError.Code != 13 {
				mt.Fatalf("ownership failure became a route or not-found: %+v %v", result, err)
			}
		})
	}
	for stage, collection := range []string{"project_domain_authorities", "project_domains", "projects", "tenants"} {
		mt.Run("missing "+collection, func(mt *mtest.T) {
			service, principal, _, responses := routingContractSetup(mt)
			responses[stage] = routingContractCursor(mt, collection)
			mt.AddMockResponses(responses[:stage+1]...)
			result, err := service.ResolveDomainRouting(context.Background(), principal, "shop.example.test")
			want := repositories.ErrDomainNotFound
			if stage == 0 {
				want = ErrDomainUnavailable
			}
			if result != nil || !errors.Is(err, want) {
				mt.Fatalf("missing owner: %+v %v, want %v", result, err, want)
			}
		})
	}
	for _, mode := range []string{"legacy", "wrong binding"} {
		mt.Run(mode, func(mt *mtest.T) {
			service, principal, _, _ := routingContractSetup(mt)
			authorityMode := mode
			if mode == "wrong binding" {
				authorityMode = "native"
			}
			mt.AddMockResponses(routingContractCursor(mt, "project_domain_authorities", bson.M{"_id": principal.TargetID, "mode": authorityMode, "bindingHash": "other-target"}))
			result, err := service.ResolveDomainRouting(context.Background(), principal, "shop.example.test")
			if result != nil || !errors.Is(err, ErrDomainUnavailable) {
				mt.Fatalf("invalid authority routed: %+v %v", result, err)
			}
		})
	}
	mt.Run("duplicate platform slug", func(mt *mtest.T) {
		service, principal, _, responses := routingContractSetup(mt)
		mt.AddMockResponses(responses[0], responses[2], routingContractCursor(mt, "projects", bson.M{"n": 2}))
		result, err := service.ResolveProjectDomainRouting(context.Background(), principal, "store")
		if result != nil || !errors.Is(err, ErrDomainUnavailable) {
			mt.Fatalf("ambiguous platform slug routed: %+v %v", result, err)
		}
	})
	mt.Run("foreign principal and malformed hostname", func(mt *mtest.T) {
		service, principal, _, _ := routingContractSetup(mt)
		foreign := principal
		foreign.TenantID = primitive.NewObjectID()
		if _, err := service.ResolveDomainRouting(context.Background(), foreign, "shop.example.test"); !errors.Is(err, ErrDomainRuntimeUnauthorized) {
			mt.Fatalf("foreign principal authorized: %v", err)
		}
		for _, host := range []string{"https://shop.example.test", "nested.store.platform.example.test"} {
			if _, err := service.ResolveDomainRouting(context.Background(), principal, host); !errors.Is(err, repositories.ErrDomainNotFound) {
				mt.Fatalf("malformed host %s: %v", host, err)
			}
		}
		if _, err := service.ResolveProjectDomainRouting(context.Background(), principal, "../store"); !errors.Is(err, repositories.ErrDomainNotFound) {
			mt.Fatalf("unsafe slug accepted: %v", err)
		}
		if len(mt.GetAllStartedEvents()) != 0 {
			mt.Fatal("invalid caller reached domain storage")
		}
	})
}
