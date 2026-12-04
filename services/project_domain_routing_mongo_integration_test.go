//go:build integration

package services

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestDomainRuntimeLiveRoutingRejectsInactiveAndQuarantined(t *testing.T) {
	f, r, scope, d, _, _, w := domainWorkerFixture(t)
	_, _ = f.DB.Collection("project_domain_authorities").InsertOne(f.Ctx, bson.M{"_id": "shared", "mode": "native", "generation": int64(1)})
	w.config.Targets[0].BaseDomains = []string{"platform.example.com"}
	w.config.RuntimeCredentials = []models.DomainRuntimeCredential{{ID: "runtime", TargetID: "shared", TenantID: scope.TenantID, TokenEnv: "TEST_RUNTIME"}}
	router := NewDomainRoutingService(r, w.config)
	principal := models.DomainRuntimePrincipal{TenantID: scope.TenantID, TargetID: "shared"}
	if _, err := router.ResolveDomainRouting(f.Ctx, principal, d.Hostname); !errors.Is(err, repositories.ErrDomainNotFound) {
		t.Fatalf("unverified hostname resolved: %v", err)
	}
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt.Add(time.Minute))
	if _, err := r.SetPrimary(f.Ctx, models.DomainMutationInput{Scope: scope, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: d.CreatedAt.Add(time.Minute), Policy: w.config.Policy}); err != nil {
		t.Fatal(err)
	}
	mapping, err := router.ResolveDomainRouting(f.Ctx, principal, "EXAMPLE.COM.")
	if err != nil || mapping.ProjectID != scope.ProjectID || mapping.TenantID != scope.TenantID || mapping.PrimaryHostname != "example.com" {
		t.Fatalf("wrong runtime routing: %+v %v", mapping, err)
	}
	snapshot, err := router.ResolveProjectDomainRouting(f.Ctx, principal, "project")
	if err != nil || snapshot.PrimaryHostname != "example.com" {
		t.Fatalf("platform snapshot: %+v %v", snapshot, err)
	}
	_, _ = f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": d.ID}, bson.M{"$set": bson.M{"operationState": "quarantined"}})
	if _, err = router.ResolveDomainRouting(f.Ctx, principal, d.Hostname); !errors.Is(err, repositories.ErrDomainNotFound) {
		t.Fatal("quarantined mapping remained routable")
	}
	_, _ = f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": d.ID}, bson.M{"$set": bson.M{"operationState": "idle"}})
	_, _ = f.DB.Collection("projects").UpdateOne(f.Ctx, bson.M{"_id": scope.ProjectID}, bson.M{"$set": bson.M{"isActive": false}})
	if _, err = router.ResolveDomainRouting(f.Ctx, principal, d.Hostname); !errors.Is(err, repositories.ErrDomainNotFound) {
		t.Fatal("deactivated project resolved from an earlier lookup")
	}
	_, _ = f.DB.Collection("projects").UpdateOne(f.Ctx, bson.M{"_id": scope.ProjectID}, bson.M{"$set": bson.M{"isActive": true}})
	_, _ = f.DB.Collection("tenants").UpdateOne(f.Ctx, bson.M{"_id": scope.TenantID}, bson.M{"$set": bson.M{"isActive": false}})
	if _, err = router.ResolveDomainRouting(f.Ctx, principal, d.Hostname); !errors.Is(err, repositories.ErrDomainNotFound) {
		t.Fatal("deactivated tenant resolved")
	}
}

func TestDomainProjectLifecycleDeletionPreservesCleanupAfterProjectIsGone(t *testing.T) {
	f, r, s, d, p, _, w := domainWorkerFixture(t)
	_, _ = f.DB.Collection("project_domain_authorities").InsertOne(f.Ctx, bson.M{"_id": "shared", "mode": "native", "generation": int64(1)})
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt.Add(time.Minute))
	if err := r.PrepareProjectDomainDeletion(f.Ctx, s, d.CreatedAt.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := r.PrepareProjectDomainDeletion(f.Ctx, s, d.CreatedAt.Add(2*time.Minute)); err != nil {
		t.Fatalf("deletion preparation is not idempotent: %v", err)
	}
	_, _ = f.DB.Collection("projects").DeleteOne(f.Ctx, bson.M{"_id": s.ProjectID})
	got, err := r.Get(f.Ctx, s, d.ID)
	if err != nil || got.Status != "removing" {
		t.Fatalf("project deletion erased cleanup: %+v %v", got, err)
	}
	if _, err = w.ProcessNext(f.Ctx, "cleanup", d.CreatedAt.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Get(f.Ctx, s, d.ID); !errors.Is(err, repositories.ErrDomainNotFound) || p.attached {
		t.Fatalf("orphaned provider attachment/claim: %v attached=%v", err, p.attached)
	}
	if n, err := f.DB.Collection("project_domain_events").CountDocuments(f.Ctx, bson.M{"domainId": d.ID, "operation": "released"}); err != nil || n != 1 {
		t.Fatalf("durable deletion audit missing: %d %v", n, err)
	}
}

func TestDomainRuntimeResolvesEveryTrustedPlatformBase(t *testing.T) {
	f, r, scope, _, _, _, w := domainWorkerFixture(t)
	w.config.Targets[0].BaseDomains = []string{"platform.example.com", "secondary.example.com"}
	_, err := f.DB.Collection("project_domain_authorities").UpdateOne(f.Ctx, bson.M{"_id": "shared"}, bson.M{"$set": bson.M{"bindingHash": models.DomainTargetBinding(w.config.Targets[0])}})
	if err != nil {
		t.Fatal(err)
	}
	w.config.RuntimeCredentials = []models.DomainRuntimeCredential{{ID: "runtime", TargetID: "shared", TenantID: scope.TenantID, TokenEnv: "TEST_RUNTIME"}}
	router := NewDomainRoutingService(r, w.config)
	p := models.DomainRuntimePrincipal{TenantID: scope.TenantID, TargetID: "shared"}
	for _, host := range []string{"project.platform.example.com", "project.secondary.example.com"} {
		got, err := router.ResolveDomainRouting(f.Ctx, p, host)
		if err != nil || got.Hostname != host || got.ProjectID != scope.ProjectID {
			t.Fatalf("platform %s: %+v %v", host, got, err)
		}
	}
	if _, err = router.ResolveDomainRouting(f.Ctx, p, "nested.project.secondary.example.com"); !errors.Is(err, repositories.ErrDomainNotFound) {
		t.Fatalf("invalid platform label: %v", err)
	}
}

func TestDomainRuntimeRetainsHostAndPrimaryBeyondFormerAliasTruncation(t *testing.T) {
	f, r, scope, _, _, _, w := domainWorkerFixture(t)
	ready := models.DomainObservation{Status: models.DomainReady, CheckedAt: time.Now(), Source: "fixture"}
	rows := make([]interface{}, 1005)
	var primary primitive.ObjectID
	for i := range rows {
		id := primitive.NewObjectID()
		if i == len(rows)-1 {
			primary = id
		}
		rows[i] = models.ProjectDomain{ID: id, TenantID: scope.TenantID, ProjectID: scope.ProjectID, Hostname: fmt.Sprintf("alias-%04d.example.test", i), DeploymentTargetID: "shared", Status: "active", OperationState: "idle", Ownership: ready, ProviderOwnership: ready, DNS: ready, TLS: ready, Routing: ready}
	}
	if _, err := f.DB.Collection("project_domains").InsertMany(f.Ctx, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.Collection("projects").UpdateOne(f.Ctx, bson.M{"_id": scope.ProjectID}, bson.M{"$set": bson.M{"primaryDomainId": primary}}); err != nil {
		t.Fatal(err)
	}
	w.config.RuntimeCredentials = []models.DomainRuntimeCredential{{ID: "runtime", TenantID: scope.TenantID, TargetID: "shared", TokenEnv: "TEST_RUNTIME"}}
	result, err := NewDomainRoutingService(r, w.config).ResolveDomainRouting(f.Ctx, models.DomainRuntimePrincipal{TenantID: scope.TenantID, TargetID: "shared"}, "alias-1003.example.test")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, host := range result.ActiveHostnames {
		found = found || host == result.Hostname
	}
	if !found || len(result.ActiveHostnames) != 1005 || result.PrimaryHostname != "alias-1004.example.test" {
		t.Fatalf("host or primary lost after1000aliases: count=%d found=%v primary=%q", len(result.ActiveHostnames), found, result.PrimaryHostname)
	}
}
