//go:build integration

package repositories

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func domainFixture(t *testing.T) (*testmongo.Fixture, *ProjectDomainRepository, models.DomainScope) {
	t.Helper()
	f := testmongo.New(t)
	r := NewProjectDomainRepository(f.DB)
	if err := r.EnsureIndexes(f.Ctx); err != nil {
		t.Fatal(err)
	}
	s := models.DomainScope{TenantID: primitive.NewObjectID(), ProjectID: primitive.NewObjectID()}
	if _, err := f.DB.Collection("project_domain_authorities").InsertOne(f.Ctx, bson.M{"_id": "shared", "mode": "native", "bindingHash": "registry-fixture", "generation": int64(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.Collection("tenants").InsertOne(f.Ctx, bson.M{"_id": s.TenantID, "isActive": true, "slug": "acme"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.Collection("projects").InsertOne(f.Ctx, bson.M{"_id": s.ProjectID, "tenantId": s.TenantID, "isActive": true, "slug": "test", "tenantSlug": "acme"}); err != nil {
		t.Fatal(err)
	}
	return f, r, s
}
func domainInput(scope models.DomainScope, hostname string) models.DomainReservationInput {
	p := models.DefaultDomainPolicy()
	return models.DomainReservationInput{Scope: scope, Hostname: hostname, ActorID: primitive.NewObjectID(), TargetID: "shared", Now: time.Now().UTC(), Policy: p, Allowance: models.DomainAllowance{ProjectLimit: 10, TenantLimit: 100}, Challenge: models.DomainDNSRecord{Type: "TXT", Value: "independent-fixture-proof"}}
}

func TestDomainRegistryClaimsAreGlobalAndScoped(t *testing.T) {
	f, r, s := domainFixture(t)
	d, err := r.Reserve(f.Ctx, domainInput(s, "www.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	other := s
	other.ProjectID = primitive.NewObjectID()
	_, _ = f.DB.Collection("projects").InsertOne(f.Ctx, bson.M{"_id": other.ProjectID, "tenantId": s.TenantID, "isActive": true})
	if _, err = r.Reserve(f.Ctx, domainInput(other, "www.example.com")); !errors.Is(err, ErrDomainConflict) {
		t.Fatalf("duplicate hostname: %v", err)
	}
	if _, err = r.Get(f.Ctx, other, d.ID); !errors.Is(err, ErrDomainNotFound) {
		t.Fatalf("cross-project read: %v", err)
	}
	if n, _ := f.DB.Collection("project_domain_jobs").CountDocuments(f.Ctx, bson.M{"domainId": d.ID}); n != 1 {
		t.Fatalf("creation jobs=%d", n)
	}
	if d.Challenge.Name != "_autotable-verification.www.example.com" || d.Status != "pending" {
		t.Fatalf("reservation not pending with exact proof: %+v", d)
	}
}

func TestDomainQuotaConcurrentTenantSlot(t *testing.T) {
	f, r, s := domainFixture(t)
	var success atomic.Int32
	var unexpected atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		project := primitive.NewObjectID()
		_, err := f.DB.Collection("projects").InsertOne(f.Ctx, bson.M{"_id": project, "tenantId": s.TenantID, "isActive": true})
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(i int, project primitive.ObjectID) {
			defer wg.Done()
			input := domainInput(models.DomainScope{TenantID: s.TenantID, ProjectID: project}, fmt.Sprintf("site%d.example.com", i))
			input.Allowance.TenantLimit = 1
			_, err := r.Reserve(f.Ctx, input)
			if err == nil {
				success.Add(1)
			} else if !errors.Is(err, ErrDomainQuota) {
				unexpected.Add(1)
				t.Log(err)
			}
		}(i, project)
	}
	wg.Wait()
	if success.Load() != 1 || unexpected.Load() != 0 {
		t.Fatalf("successful=%d unexpected=%d", success.Load(), unexpected.Load())
	}
}

func TestDomainQuotaIncludesQuarantineAndEntitlementDowngrade(t *testing.T) {
	f, r, s := domainFixture(t)
	d, err := r.Reserve(f.Ctx, domainInput(s, "first.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": d.ID}, bson.M{"$set": bson.M{"status": "failed", "operationState": "quarantined"}})
	in := domainInput(s, "second.example.com")
	in.Allowance.ProjectLimit = 1
	if _, err = r.Reserve(f.Ctx, in); !errors.Is(err, ErrDomainQuota) {
		t.Fatalf("quarantine freed capacity: %v", err)
	}
	if _, err = r.Get(f.Ctx, s, d.ID); err != nil {
		t.Fatalf("downgrade disconnected existing claim: %v", err)
	}
}

func TestDomainRegistryVerificationCoalescesAndCannotRenewExpiry(t *testing.T) {
	f, r, s := domainFixture(t)
	d, err := r.Reserve(f.Ctx, domainInput(s, "pending.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	in := models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: d.CreatedAt.Add(2 * time.Minute), Policy: models.DefaultDomainPolicy()}
	for i := 0; i < 2; i++ {
		if _, err = r.QueueVerification(f.Ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.Get(f.Ctx, s, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ReservationExpiresAt.Equal(d.ReservationExpiresAt) {
		t.Fatalf("Verify changed reservation: before=%s after=%s", d.ReservationExpiresAt.Format(time.RFC3339Nano), got.ReservationExpiresAt.Format(time.RFC3339Nano))
	}
	if n, _ := f.DB.Collection("project_domain_jobs").CountDocuments(f.Ctx, bson.M{"domainId": d.ID, "status": bson.M{"$in": bson.A{"queued", "leased"}}}); n != 1 {
		t.Fatalf("duplicate jobs=%d", n)
	}
}

func TestDomainRegistryExpiredLeaseCannotDispatchOverOutstandingMutation(t *testing.T) {
	f, r, s := domainFixture(t)
	in := domainInput(s, "leased.example.com")
	d, err := r.Reserve(f.Ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.LeaseNext(f.Ctx, "worker-a", in.Now)
	if err != nil || a == nil {
		t.Fatalf("first lease: %v", err)
	}
	if _, err = r.RecordDispatch(f.Ctx, models.DomainOperationInput{Job: *a, Kind: "attach", Now: in.Now}); err != nil {
		t.Fatal(err)
	}
	b, err := r.LeaseNext(f.Ctx, "worker-b", in.Now.Add(time.Minute))
	if err != nil || b == nil || !b.Recovered {
		t.Fatalf("lease recovery: %+v %v", b, err)
	}
	if _, err = r.RecordDispatch(f.Ctx, models.DomainOperationInput{Job: *b, Kind: "detach", Now: in.Now.Add(time.Minute)}); !errors.Is(err, ErrDomainQuarantined) {
		t.Fatalf("overlapping provider mutation for %s: %v", d.ID.Hex(), err)
	}
}

func TestDomainRegistryPrimaryCannotSurviveRemoval(t *testing.T) {
	f, r, s := domainFixture(t)
	d, err := r.Reserve(f.Ctx, domainInput(s, "primary.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": d.ID}, bson.M{"$set": bson.M{"status": "active", "operationState": "idle"}})
	in := models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: time.Now(), Policy: models.DefaultDomainPolicy()}
	if _, err = r.SetPrimary(f.Ctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err = r.BeginRemoval(f.Ctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err = r.SetPrimary(f.Ctx, in); !errors.Is(err, ErrDomainBusy) {
		t.Fatalf("removing domain became primary: %v", err)
	}
	var project models.Project
	if err = f.DB.Collection("projects").FindOne(f.Ctx, bson.M{"_id": s.ProjectID}).Decode(&project); err != nil {
		t.Fatal(err)
	}
	if !project.PrimaryDomainID.IsZero() {
		t.Fatal("removed primary retained on project")
	}
}

func TestDomainQuotaRequestWindowAndCooldown(t *testing.T) {
	f, r, s := domainFixture(t)
	in := domainInput(s, "one.example.com")
	in.Policy.CreateProjectHour = 1
	d, err := r.Reserve(f.Ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Hostname = "two.example.com"
	var limited *DomainRateLimitError
	if _, err = r.Reserve(f.Ctx, in); !errors.As(err, &limited) || limited.RetryAfter <= 0 {
		t.Fatalf("creation window not enforced: %v", err)
	}
	// Mark the first job done to exercise a new manual request instead of coalescing.
	_, _ = f.DB.Collection("project_domain_jobs").UpdateMany(f.Ctx, bson.M{"domainId": d.ID}, bson.M{"$set": bson.M{"status": "done"}})
	m := models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: in.Now.Add(2 * time.Minute), Policy: models.DefaultDomainPolicy()}
	if _, err = r.QueueVerification(f.Ctx, m); err != nil {
		t.Fatal(err)
	}
	_, _ = f.DB.Collection("project_domain_jobs").UpdateMany(f.Ctx, bson.M{"domainId": d.ID}, bson.M{"$set": bson.M{"status": "done"}})
	if _, err = r.QueueVerification(f.Ctx, m); !errors.As(err, &limited) {
		t.Fatalf("manual cooldown not enforced: %v", err)
	}
}

func TestDomainRegistryCustomAllowanceCannotExceedRoutingCeiling(t *testing.T) {
	f, r, scope := domainFixture(t)
	rows := make([]interface{}, 10000)
	for i := range rows {
		rows[i] = bson.M{"_id": primitive.NewObjectID(), "tenantId": scope.TenantID, "projectId": scope.ProjectID, "hostname": fmt.Sprintf("held-%05d.example.test", i), "ownershipStatus.status": models.DomainReady}
	}
	// Use a nested persisted observation rather than a dotted document key.
	for _, row := range rows {
		document := row.(bson.M)
		delete(document, "ownershipStatus.status")
		document["ownershipStatus"] = bson.M{"status": models.DomainReady}
	}
	if _, err := f.DB.Collection("project_domains").InsertMany(f.Ctx, rows); err != nil {
		t.Fatal(err)
	}
	input := domainInput(scope, "overflow.example.test")
	input.Allowance = models.DomainAllowance{ProjectLimit: 20000, TenantLimit: 20000}
	if _, err := r.Reserve(f.Ctx, input); !errors.Is(err, ErrDomainQuota) {
		t.Fatalf("custom allowance bypassed supported cardinality: %v", err)
	}
}
