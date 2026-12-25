package services

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
	"strings"
	"testing"
)

func sharedRoutingConfig(t testing.TB) models.ProjectDomainConfig {
	t.Helper()
	var c models.ProjectDomainConfig
	if err := json.Unmarshal([]byte(`{"Enabled":true,"Targets":[{"id":"sites","allTenants":true,"baseDomains":["sites.example.com"]}],"RuntimeCredentials":[{"id":"runtime","targetId":"sites","allTenants":true,"tokenEnv":"SHARED_TEST_TOKEN"}]}`), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSharedRuntimeCredentialIsTargetBound(t *testing.T) {
	const secret = "shared-test-token-at-least-thirty-two-characters"
	t.Setenv("SHARED_TEST_TOKEN", secret)
	s := NewDomainRoutingService(nil, sharedRoutingConfig(t))
	p, err := s.Authenticate(secret)
	if err != nil || p.TargetID != "sites" {
		t.Fatalf("shared runtime not authenticated: %+v %v", p, err)
	}
	p.TargetID = "other"
	if _, err = s.ResolveDomainRouting(context.Background(), p, "northwind--store.sites.example.com"); !errors.Is(err, ErrDomainRuntimeUnauthorized) {
		t.Fatalf("credential escaped target: %v", err)
	}
}

func TestSharedRoutingSeparatesIdenticallyNamedTenantProjects(t *testing.T) {
	const secret = "shared-test-token-at-least-thirty-two-characters"
	t.Setenv("SHARED_TEST_TOKEN", secret)
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, slug := range []string{"northwind", "contoso", "ab"} {
		mt.Run(slug, func(mt *mtest.T) {
			c := sharedRoutingConfig(mt)
			s := NewDomainRoutingService(repositories.NewProjectDomainRepository(mt.DB), c)
			p, err := s.Authenticate(secret)
			if err != nil {
				mt.Fatalf("authenticate: %v", err)
			}
			tenant, project := primitive.NewObjectID(), primitive.NewObjectID()
			mt.AddMockResponses(
				routingContractCursor(mt, "project_domain_authorities", bson.M{"_id": "sites", "mode": "native", "bindingHash": models.DomainTargetBinding(c.Targets[0])}),
				routingContractCursor(mt, "tenants", models.Tenant{ID: tenant, Slug: slug, IsActive: true}),
				routingContractCursor(mt, "projects", models.Project{ID: project, TenantID: tenant, Slug: "store", IsActive: true}),
				routingContractCursor(mt, "projects", bson.M{"n": 1}),
				routingContractCursor(mt, "project_domains"),
			)
			host := slug + "--store.sites.example.com"
			if slug == "ab" {
				host = "t--ab--store.sites.example.com"
			}
			r, err := s.ResolveDomainRouting(context.Background(), p, host)
			if err != nil || r.TenantID != tenant || r.ProjectID != project || r.TenantSlug != slug || r.Hostname != host || len(r.PlatformHostnames) != 1 || r.PlatformHostnames[0] != host {
				mt.Fatalf("tenant-scoped route: %+v %v", r, err)
			}
			events := mt.GetAllStartedEvents()
			var tf, pf bson.M
			if err = bson.Unmarshal(events[1].Command.Lookup("filter").Document(), &tf); err != nil {
				mt.Fatal(err)
			}
			if err = bson.Unmarshal(events[2].Command.Lookup("filter").Document(), &pf); err != nil {
				mt.Fatal(err)
			}
			if tf["slug"] != slug || tf["isActive"] != true || pf["tenantId"] != tenant || pf["slug"] != "store" {
				mt.Fatalf("unscoped ownership lookup: %v %v", tf, pf)
			}
		})
	}
}

func TestSharedRoutingNeverGuessesTenantForBareProjectSlug(t *testing.T) {
	t.Setenv("SHARED_TEST_TOKEN", "shared-test-token-at-least-thirty-two-characters")
	s := NewDomainRoutingService(nil, sharedRoutingConfig(t))
	p, err := s.Authenticate("shared-test-token-at-least-thirty-two-characters")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ResolveProjectDomainRouting(context.Background(), p, "store"); !errors.Is(err, repositories.ErrDomainNotFound) {
		t.Fatalf("unqualified project selected a tenant: %v", err)
	}
}

func TestSharedTargetIncludesNewTenantDomainJobs(t *testing.T) {
	c := sharedRoutingConfig(t)
	tenant := primitive.NewObjectID()
	w := NewProjectDomainWorker(nil, nil, nil, c)
	target, ok := w.target(models.ProjectDomain{TenantID: tenant, DeploymentTargetID: "sites"})
	if !ok || target.ID != "sites" {
		t.Fatal("new tenant custom-domain job cannot use shared hosting")
	}
	if _, ok = w.target(models.ProjectDomain{TenantID: tenant, DeploymentTargetID: "foreign"}); ok {
		t.Fatal("job escaped deployment target")
	}
}

func TestSharedRoutingFailsClosedForAmbiguousTenantSlug(t *testing.T) {
	t.Setenv("SHARED_TEST_TOKEN", "shared-test-token-at-least-thirty-two-characters")
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("duplicate tenant slug", func(mt *mtest.T) {
		c := sharedRoutingConfig(mt)
		s := NewDomainRoutingService(repositories.NewProjectDomainRepository(mt.DB), c)
		p, e := s.Authenticate("shared-test-token-at-least-thirty-two-characters")
		if e != nil {
			mt.Fatal(e)
		}
		mt.AddMockResponses(routingContractCursor(mt, "project_domain_authorities", bson.M{"_id": "sites", "mode": "native", "bindingHash": models.DomainTargetBinding(c.Targets[0])}), routingContractCursor(mt, "tenants", models.Tenant{ID: primitive.NewObjectID(), Slug: "northwind", IsActive: true}, models.Tenant{ID: primitive.NewObjectID(), Slug: "northwind", IsActive: true}))
		if _, e = s.ResolveDomainRouting(context.Background(), p, "northwind--store.sites.example.com"); !errors.Is(e, ErrDomainUnavailable) {
			mt.Fatalf("ambiguous tenant was selected: %v", e)
		}
	})
}

func TestSharedRoutingKeepsVerifiedCustomHostWhenDerivedAliasIsTooLong(t *testing.T) {
	t.Setenv("SHARED_TEST_TOKEN", "shared-test-token-at-least-thirty-two-characters")
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	mt.Run("valid custom domain", func(mt *mtest.T) {
		c := sharedRoutingConfig(mt)
		tenant, project, domain := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
		s := NewDomainRoutingService(repositories.NewProjectDomainRepository(mt.DB), c)
		p, err := s.Authenticate("shared-test-token-at-least-thirty-two-characters")
		if err != nil {
			mt.Fatal(err)
		}
		mt.AddMockResponses(
			routingContractCursor(mt, "project_domain_authorities", bson.M{"_id": "sites", "mode": "native", "bindingHash": models.DomainTargetBinding(c.Targets[0])}),
			routingContractCursor(mt, "project_domains", models.ProjectDomain{ID: domain, TenantID: tenant, ProjectID: project, Hostname: "shop.example.com"}),
			routingContractCursor(mt, "projects", models.Project{ID: project, TenantID: tenant, Slug: strings.Repeat("p", 40), IsActive: true}),
			routingContractCursor(mt, "tenants", models.Tenant{ID: tenant, Slug: strings.Repeat("t", 30), IsActive: true}),
			routingContractCursor(mt, "project_domains", bson.M{"_id": domain, "hostname": "shop.example.com"}),
		)
		r, err := s.ResolveDomainRouting(context.Background(), p, "shop.example.com")
		if err != nil || r.Hostname != "shop.example.com" || len(r.PlatformHostnames) != 0 {
			mt.Fatalf("long-name tenant lost its verified domain: %+v %v", r, err)
		}
	})
}
