//go:build integration

package services

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/observability"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
)

type domainWorkerProvider struct {
	inspectCalls     int
	detachCalls      int
	dnsMisconfigured bool
	tlsUnavailable   bool
	verifyCalls      int
	ownershipPending bool
	mu               sync.Mutex
	attached         bool
	tlsReady         bool
	detachStarted    chan struct{}
	detachRelease    chan struct{}
	inspectError     error
	attachError      error
	attachCalls      int
	detachError      error
}

func (p *domainWorkerProvider) state() models.ProviderDomainState {
	ready := models.DomainObservation{Status: models.DomainReady, CheckedAt: time.Now(), Source: "fixture"}
	s := models.ProviderDomainState{Attached: p.attached, Ownership: ready, DNS: ready, Routing: ready, TLS: ready, DNSRecords: []models.DomainDNSRecord{{Type: "A", Name: "example.com", Value: "203.0.113.10"}}}
	if p.ownershipPending {
		s.Ownership.Status = models.DomainPending
	}
	if p.dnsMisconfigured {
		s.DNS.Status = models.DomainPending
	}
	if p.tlsUnavailable {
		s.TLS = models.DomainObservation{Status: models.DomainUnknown}
	}
	if !p.tlsReady {
		s.TLS.Status = models.DomainPending
	}
	return s
}
func (p *domainWorkerProvider) Attach(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attachCalls++
	if p.attachError != nil {
		return p.state(), p.attachError
	}
	p.attached = true
	return p.state(), nil
}
func (p *domainWorkerProvider) Inspect(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inspectCalls++
	return p.state(), p.inspectError
}

func TestDomainAutomaticBudgetPausePreservesOwnedClaimAndManualCheck(t *testing.T) {
	f, r, s, d, p, _, w := domainWorkerFixture(t)
	p.tlsReady = false
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt.Add(time.Minute))
	_, _ = f.DB.Collection("project_domains").UpdateOne(f.Ctx, bson.M{"_id": d.ID}, bson.M{"$set": bson.M{"autoCheckCount": 160}})
	if _, err := w.ProcessNext(f.Ctx, "restart", d.CreatedAt.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	paused, err := r.Get(f.Ctx, s, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if paused.AutoCheckCount != 160 || paused.NextCheckAt != nil || paused.Status != "pending" {
		t.Fatalf("automatic budget was reset/exceeded: %+v", paused)
	}
	if err = r.ExpireUnverifiedClaims(f.Ctx, d.CreatedAt.Add(73*time.Hour)); err != nil {
		t.Fatal(err)
	}
	owned, err := r.Get(f.Ctx, s, d.ID)
	if err != nil || owned.Status == "removing" {
		t.Fatalf("owned claim expired: %+v %v", owned, err)
	}
	p.tlsReady = true
	manualAt := d.CreatedAt.Add(73 * time.Hour)
	if _, err = r.QueueVerification(f.Ctx, models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: manualAt, Policy: models.DefaultDomainPolicy()}); err != nil {
		t.Fatal(err)
	}
	if _, err = w.ProcessNext(f.Ctx, "manual", manualAt); err != nil {
		t.Fatal(err)
	}
	active, err := r.Get(f.Ctx, s, d.ID)
	if err != nil || active.Status != "active" || active.AutoCheckCount != 160 || !active.ReservationExpiresAt.Equal(d.ReservationExpiresAt) {
		t.Fatalf("manual retry reset reservation/budget: %+v %v", active, err)
	}
}

func TestDomainWorkerProviderSlotsAreGlobalAndRetainUncertainMutation(t *testing.T) {
	f, r, s, d, _, _, _ := domainWorkerFixture(t)
	a, err := r.LeaseNext(f.Ctx, "a", d.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	slot, err := r.AcquireProviderSlot(f.Ctx, *a, "shared", 1, d.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	other := models.DomainScope{TenantID: s.TenantID, ProjectID: primitive.NewObjectID()}
	_, _ = f.DB.Collection("projects").InsertOne(f.Ctx, bson.M{"_id": other.ProjectID, "tenantId": other.TenantID, "isActive": true})
	_, err = r.Reserve(f.Ctx, models.DomainReservationInput{Scope: other, Hostname: "other.example.com", ActorID: primitive.NewObjectID(), TargetID: "shared", Now: d.CreatedAt, Policy: models.DefaultDomainPolicy(), Allowance: models.DomainAllowance{ProjectLimit: 10, TenantLimit: 100}, Challenge: models.DomainDNSRecord{Type: "TXT", Value: "different-proof"}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.LeaseNext(f.Ctx, "b", d.CreatedAt)
	if err != nil || b == nil {
		t.Fatalf("second job: %+v %v", b, err)
	}
	var limited *repositories.DomainRateLimitError
	if _, err = r.AcquireProviderSlot(f.Ctx, *b, "shared", 1, d.CreatedAt); !errors.As(err, &limited) {
		t.Fatalf("global provider capacity bypassed: %v", err)
	}
	op, err := r.RecordDispatch(f.Ctx, models.DomainOperationInput{Job: *a, Kind: "attach", Now: d.CreatedAt, MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.ReleaseProviderSlot(f.Ctx, *slot); !errors.Is(err, repositories.ErrDomainQuarantined) {
		t.Fatalf("unsettled mutation freed slot: %v", err)
	}
	if _, err = r.AcquireProviderSlot(f.Ctx, *b, "shared", 1, d.CreatedAt.Add(time.Minute)); !errors.As(err, &limited) {
		t.Fatalf("lease expiry freed ambiguous provider slot: %v", err)
	}
	if err = r.ApplyOperationAcknowledgement(f.Ctx, *op, true, d.CreatedAt.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err = r.AcquireProviderSlot(f.Ctx, *b, "shared", 1, d.CreatedAt.Add(2*time.Minute)); err != nil {
		t.Fatalf("settled operation never freed capacity: %v", err)
	}
}

func TestDomainWorkerUnexpectedAttachmentIsNeverDetached(t *testing.T) {
	f, r, s, d, p, _, w := domainWorkerFixture(t)
	p.attached = true
	if _, err := r.BeginRemoval(f.Ctx, models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: d.CreatedAt, Policy: models.DefaultDomainPolicy()}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ProcessNext(f.Ctx, "worker", d.CreatedAt); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(f.Ctx, s, d.ID)
	if err != nil || got.OperationState != "quarantined" || !p.attached {
		t.Fatalf("unowned provider infrastructure was removed: %+v %v", got, err)
	}
	n, err := f.DB.Collection("project_domain_events").CountDocuments(f.Ctx, bson.M{"domainId": d.ID, "operation": "quarantine"})
	if err != nil || n != 1 {
		t.Fatalf("quarantine audit missing: %d %v", n, err)
	}
}

func TestDomainWorkerPermanentErrorAndStaleProof(t *testing.T) {
	f, r, s, d, p, _, w := domainWorkerFixture(t)
	p.inspectError = &DomainProviderError{Code: "certificate_visibility_unavailable", Permanent: true}
	if _, err := w.ProcessNext(f.Ctx, "worker", d.CreatedAt); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(f.Ctx, s, d.ID)
	if err != nil || got.Status != "failed" || got.NextCheckAt != nil || got.LastErrorCode != "certificate_visibility_unavailable" {
		t.Fatalf("permanent provider failure not visible: %+v %v", got, err)
	}
	p.inspectError = nil
	if _, err = r.QueueVerification(f.Ctx, models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: d.CreatedAt.Add(time.Minute), Policy: models.DefaultDomainPolicy()}); err != nil {
		t.Fatal(err)
	}
	j, err := r.LeaseNext(f.Ctx, "stale-proof", d.CreatedAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.BeginRemoval(f.Ctx, models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: d.CreatedAt.Add(time.Minute), Policy: models.DefaultDomainPolicy()}); err != nil {
		t.Fatal(err)
	}
	ready := models.DomainObservation{Status: models.DomainReady, CheckedAt: d.CreatedAt.Add(time.Minute)}
	err = r.FinishCheck(f.Ctx, models.DomainCheckResult{Job: *j, Ownership: ready, State: models.ProviderDomainState{Attached: true, Ownership: ready, DNS: ready, TLS: ready, Routing: ready}, Now: d.CreatedAt.Add(time.Minute), Policy: models.DefaultDomainPolicy()})
	if !errors.Is(err, repositories.ErrDomainVersion) {
		t.Fatalf("stale proof activated removing generation: %v", err)
	}
}
func (p *domainWorkerProvider) Verify(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.verifyCalls++
	return p.state(), nil
}
func (p *domainWorkerProvider) Detach(ctx context.Context, _ models.DomainDeploymentTarget, _ string) error {
	if p.detachStarted != nil {
		close(p.detachStarted)
		select {
		case <-p.detachRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	p.mu.Lock()
	p.detachCalls++
	if p.detachError != nil {
		err := p.detachError
		p.mu.Unlock()
		return err
	}
	p.attached = false
	p.mu.Unlock()
	return nil
}

func TestDomainWorkerRemovalFailureIsVisibleAndRetryable(t *testing.T) {
	f, r, s, d, p, _, w := domainWorkerFixture(t)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt.Add(time.Minute))
	removeAt := d.CreatedAt.Add(2 * time.Minute)
	_, err := r.BeginRemoval(f.Ctx, models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: removeAt, Policy: models.DefaultDomainPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	p.detachError = &DomainProviderError{Code: "provider_request_rejected", Permanent: true}
	if _, err = w.ProcessNext(f.Ctx, "remove", removeAt); err != nil {
		t.Fatal(err)
	}
	failed, err := r.Get(f.Ctx, s, d.ID)
	if err != nil || failed.Status != "removing" || failed.OperationState != "failed" || failed.LastErrorCode != "provider_request_rejected" {
		t.Fatalf("provider cleanup failure was hidden or released: %+v %v", failed, err)
	}
	if n, err := f.DB.Collection("project_domain_jobs").CountDocuments(f.Ctx, bson.M{"domainId": d.ID, "kind": "remove", "status": "failed"}); err != nil || n != 1 {
		t.Fatalf("permanent removal kept retrying silently: %d %v", n, err)
	}
	p.detachError = nil
	_, err = r.BeginRemoval(f.Ctx, models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: removeAt.Add(time.Minute), Policy: models.DefaultDomainPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.ProcessNext(f.Ctx, "retry", removeAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Get(f.Ctx, s, d.ID); !errors.Is(err, repositories.ErrDomainNotFound) {
		t.Fatalf("explicit removal retry did not settle cleanup: %v", err)
	}
}

func TestDomainAutomaticActiveMappingSurvivesProviderInspectionFailure(t *testing.T) {
	f, r, s, d, p, _, w := domainWorkerFixture(t)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt.Add(time.Minute))
	p.inspectError = &DomainProviderError{Code: "certificate_visibility_unavailable", Permanent: true}
	if _, err := r.QueueVerification(f.Ctx, models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: d.CreatedAt.Add(2 * time.Minute), Policy: w.config.Policy}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ProcessNext(f.Ctx, "manual", d.CreatedAt.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(f.Ctx, s, d.ID)
	if err != nil || got.Status != "active" || got.TLS.Status != models.DomainReady || got.LastErrorCode != "certificate_visibility_unavailable" {
		t.Fatalf("provider control-plane failure disabled an already verified website: %+v %v", got, err)
	}
}

func TestDomainWorkerRemovalRetriesStopAtBudget(t *testing.T) {
	f, r, s, d, p, _, w := domainWorkerFixture(t)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt.Add(time.Minute))
	w.config.Policy.MaxRemovalAttempts = 3
	_, err := r.BeginRemoval(f.Ctx, models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: d.CreatedAt.Add(2 * time.Minute), Policy: w.config.Policy})
	if err != nil {
		t.Fatal(err)
	}
	p.detachError = &DomainProviderError{Code: "provider_rate_limited", RetryAfter: time.Second}
	for i := 0; i < 3; i++ {
		if _, err = w.ProcessNext(f.Ctx, "retry", d.CreatedAt.Add(time.Duration(2+2*i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.Get(f.Ctx, s, d.ID)
	if err != nil || got.OperationState != "failed" {
		t.Fatalf("retry budget did not stop cleanup attempts: %+v %v", got, err)
	}
	if found, err := w.ProcessNext(f.Ctx, "after-budget", d.CreatedAt.Add(10*time.Minute)); err != nil || found {
		t.Fatalf("automatic removal work continued after budget: found=%v err=%v", found, err)
	}
}

type domainTXT struct{ values []string }

func (d *domainTXT) LookupTXT(context.Context, string) ([]string, error) {
	return append([]string(nil), d.values...), nil
}

func domainWorkerFixture(t *testing.T) (*testmongo.Fixture, *repositories.ProjectDomainRepository, models.DomainScope, *models.ProjectDomain, *domainWorkerProvider, *domainTXT, *ProjectDomainWorker) {
	t.Helper()
	f := testmongo.New(t)
	r := repositories.NewProjectDomainRepository(f.DB)
	if err := r.EnsureIndexes(f.Ctx); err != nil {
		t.Fatal(err)
	}
	s := models.DomainScope{TenantID: primitive.NewObjectID(), ProjectID: primitive.NewObjectID()}
	_, _ = f.DB.Collection("tenants").InsertOne(f.Ctx, bson.M{"_id": s.TenantID, "isActive": true, "slug": "acme"})
	_, _ = f.DB.Collection("projects").InsertOne(f.Ctx, bson.M{"_id": s.ProjectID, "tenantId": s.TenantID, "isActive": true, "slug": "project", "tenantSlug": "acme"})
	policy := models.DefaultDomainPolicy()
	config := models.ProjectDomainConfig{Enabled: true, Policy: policy, Targets: []models.DomainDeploymentTarget{{ID: "shared", Provider: "vercel", ProjectID: "prj_test", TenantIDs: []primitive.ObjectID{s.TenantID}, BaseDomains: []string{"platform.example.com"}}}}
	if _, err := f.DB.Collection("project_domain_authorities").InsertOne(f.Ctx, bson.M{"_id": "shared", "mode": "native", "bindingHash": models.DomainTargetBinding(config.Targets[0]), "generation": int64(1)}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	d, err := r.Reserve(f.Ctx, models.DomainReservationInput{Scope: s, Hostname: "example.com", ActorID: primitive.NewObjectID(), TargetID: "shared", Now: now, Policy: policy, Allowance: models.DomainAllowance{ProjectLimit: 10, TenantLimit: 100}, Challenge: models.DomainDNSRecord{Type: "TXT", Value: "fresh-claim-proof"}})
	if err != nil {
		t.Fatal(err)
	}
	p := &domainWorkerProvider{tlsReady: true}
	dns := &domainTXT{values: []string{"fresh-claim-proof"}}
	w := NewProjectDomainWorker(r, p, dns, config)
	return f, r, s, d, p, dns, w
}

func TestDomainAutomaticChecksActivateWithoutPanel(t *testing.T) {
	f, r, s, d, p, _, w := domainWorkerFixture(t)
	if found, err := w.ProcessNext(f.Ctx, "worker", d.CreatedAt); err != nil || !found {
		t.Fatalf("connect: %v", err)
	}
	got, err := r.Get(f.Ctx, s, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "pending" || got.NextCheckAt == nil || got.AttachmentProvenance != "created" {
		t.Fatalf("connection not scheduled: %+v", got)
	}
	p.mu.Lock()
	p.tlsReady = false
	p.mu.Unlock()
	if _, err = w.ProcessNext(f.Ctx, "worker", d.CreatedAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ = r.Get(f.Ctx, s, d.ID)
	if got.Status == "active" || got.Ownership.Status != models.DomainReady || got.TLS.Status == models.DomainReady {
		t.Fatalf("activated before certificate: %+v", got)
	}
	p.mu.Lock()
	p.tlsReady = true
	p.mu.Unlock()
	if _, err = w.ProcessNext(f.Ctx, "worker", d.CreatedAt.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ = r.Get(f.Ctx, s, d.ID)
	if got.Status != "active" || got.NextCheckAt != nil || got.VerifiedAt == nil {
		t.Fatalf("automatic verification failed: %+v", got)
	}
}

func TestDomainAutomaticOldProofNeverActivates(t *testing.T) {
	f, r, s, d, _, dns, w := domainWorkerFixture(t)
	dns.values = []string{"previous-claim-proof"}
	_, _ = w.ProcessNext(f.Ctx, "worker", d.CreatedAt)
	if _, err := w.ProcessNext(f.Ctx, "worker", d.CreatedAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ := r.Get(f.Ctx, s, d.ID)
	if got.Status == "active" || got.Ownership.Status == models.DomainReady {
		t.Fatalf("shared-provider/old proof activated fresh claim: %+v", got)
	}
	if _, err := w.ProcessNext(f.Ctx, "worker", d.CreatedAt.Add(73*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Get(f.Ctx, s, d.ID); err == nil && got.Status != "removing" {
		t.Fatalf("abandoned claim did not expire: %+v", got)
	}
}

func TestDomainQuarantineLateDetachReclaim(t *testing.T) {
	f, r, s, d, p, _, w := domainWorkerFixture(t)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt.Add(time.Minute))
	removeAt := d.CreatedAt.Add(2 * time.Minute)
	if _, err := r.BeginRemoval(f.Ctx, models.DomainMutationInput{Scope: s, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: removeAt, Policy: models.DefaultDomainPolicy()}); err != nil {
		t.Fatal(err)
	}
	p.detachStarted = make(chan struct{})
	p.detachRelease = make(chan struct{})
	done := make(chan error, 1)
	go func() { _, err := w.ProcessNext(f.Ctx, "worker-a", removeAt); done <- err }()
	select {
	case <-p.detachStarted:
	case <-f.Ctx.Done():
		t.Fatal("detach did not dispatch")
	}
	if _, err := w.ProcessNext(f.Ctx, "worker-b", removeAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(f.Ctx, s, d.ID)
	if err != nil || got.OperationState != "quarantined" {
		t.Fatalf("lost detach was not quarantined: %+v %v", got, err)
	}
	other := models.DomainScope{TenantID: s.TenantID, ProjectID: primitive.NewObjectID()}
	_, _ = f.DB.Collection("projects").InsertOne(f.Ctx, bson.M{"_id": other.ProjectID, "tenantId": other.TenantID, "isActive": true})
	_, err = r.Reserve(f.Ctx, models.DomainReservationInput{Scope: other, Hostname: d.Hostname, ActorID: primitive.NewObjectID(), TargetID: "shared", Now: removeAt.Add(time.Minute), Policy: models.DefaultDomainPolicy(), Allowance: models.DomainAllowance{ProjectLimit: 10, TenantLimit: 100}, Challenge: models.DomainDNSRecord{Type: "TXT", Value: "new-project-proof"}})
	if !errors.Is(err, repositories.ErrDomainConflict) {
		t.Fatalf("quarantined hostname reassigned: %v", err)
	}
	close(p.detachRelease)
	select {
	case <-done:
	case <-f.Ctx.Done():
		t.Fatal("old worker never returned")
	}
	got, err = r.Get(f.Ctx, s, d.ID)
	if err != nil || got.OperationState != "quarantined" || got.ProjectID != s.ProjectID {
		t.Fatalf("late detach released or reassigned the claim: %+v %v", got, err)
	}
}

func TestDomainReservationExpiryRace(t *testing.T) {
	f, r, s, d, _, _, _ := domainWorkerFixture(t)
	job, err := r.LeaseNext(f.Ctx, "proof-worker", d.ReservationExpiresAt.Add(-5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ready := models.DomainObservation{Status: models.DomainReady, Source: "fixture", CheckedAt: d.ReservationExpiresAt.Add(-time.Second)}
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_ = r.FinishCheck(f.Ctx, models.DomainCheckResult{Job: *job, State: models.ProviderDomainState{Attached: true, Ownership: ready, DNS: ready, TLS: ready, Routing: ready}, Ownership: ready, Now: d.ReservationExpiresAt.Add(-time.Second), Policy: models.DefaultDomainPolicy()})
	}()
	go func() {
		defer wg.Done()
		<-start
		_ = r.ExpireUnverifiedClaims(f.Ctx, d.ReservationExpiresAt.Add(time.Second))
	}()
	close(start)
	wg.Wait()
	got, err := r.Get(f.Ctx, s, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status == "active" && got.Ownership.Status != models.DomainReady {
		t.Fatal("activation without current proof")
	}
	if got.Status != "active" && got.Status != "removing" {
		t.Fatalf("race left an invalid state: %+v", got)
	}
}

func TestDomainAutomaticRetryAfterRejectedAttach(t *testing.T) {
	f, r, scope, d, p, _, w := domainWorkerFixture(t)
	p.attachError = &DomainProviderError{Code: "provider_rate_limited", RetryAfter: time.Second}
	if _, err := w.ProcessNext(f.Ctx, "initial", d.CreatedAt); err != nil {
		t.Fatal(err)
	}
	pending, err := r.Get(f.Ctx, scope, d.ID)
	if err != nil || pending.NextCheckAt == nil || pending.OperationState == "quarantined" {
		t.Fatalf("known rejection not retryable: %+v %v", pending, err)
	}
	p.attachError = nil
	if _, err = w.ProcessNext(f.Ctx, "retry", *pending.NextCheckAt); err != nil {
		t.Fatal(err)
	}
	active, err := r.Get(f.Ctx, scope, d.ID)
	if err != nil || active.Status != "active" || p.attachCalls != 2 {
		t.Fatalf("automatic retry failed: status=%s attachCalls=%d err=%v", active.Status, p.attachCalls, err)
	}
}

func TestDomainWorkerMetricsCountRecoveredAmbiguity(t *testing.T) {
	f, r, _, d, _, _, w := domainWorkerFixture(t)
	count := func() float64 {
		families, err := observability.Registry.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, family := range families {
			if family.GetName() != "domain_jobs_total" {
				continue
			}
			for _, metric := range family.Metric {
				labels := map[string]string{}
				for _, label := range metric.Label {
					labels[label.GetName()] = label.GetValue()
				}
				if labels["kind"] == "connect" && labels["outcome"] == "quarantined" {
					return metric.Counter.GetValue()
				}
			}
		}
		return 0
	}
	job, err := r.LeaseNext(f.Ctx, "crashed", d.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.RecordDispatch(f.Ctx, models.DomainOperationInput{Job: *job, Kind: "attach", Now: d.CreatedAt, MaxConcurrent: 4, TargetBinding: models.DomainTargetBinding(w.config.Targets[0])})
	if err != nil {
		t.Fatal(err)
	}
	before := count()
	if _, err = w.ProcessNext(f.Ctx, "replacement", d.CreatedAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if after := count(); after != before+1 {
		t.Fatalf("recovered ambiguous mutation not counted: before=%v after=%v", before, after)
	}
}

func TestDomainWorkerInactiveScopePreventsProviderMutation(t *testing.T) {
	for _, collection := range []string{"projects", "tenants"} {
		for _, kind := range []string{"connect", "verify"} {
			t.Run(collection+"/"+kind, func(t *testing.T) {
				f, r, scope, d, p, _, w := domainWorkerFixture(t)
				now := d.CreatedAt
				if kind == "verify" {
					if _, err := w.ProcessNext(f.Ctx, "setup", now); err != nil {
						t.Fatal(err)
					}
					if _, err := w.ProcessNext(f.Ctx, "setup", now.Add(time.Minute)); err != nil {
						t.Fatal(err)
					}
					now = now.Add(2 * time.Minute)
					if _, err := r.QueueVerification(f.Ctx, models.DomainMutationInput{Scope: scope, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: now, Policy: w.config.Policy}); err != nil {
						t.Fatal(err)
					}
					p.ownershipPending = true
				}
				id := scope.ProjectID
				if collection == "tenants" {
					id = scope.TenantID
				}
				if _, err := f.DB.Collection(collection, options.Collection().SetWriteConcern(writeconcern.Majority())).UpdateOne(f.Ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"isActive": false}}); err != nil {
					t.Fatal(err)
				}
				beforeAttach, beforeVerify := p.attachCalls, p.verifyCalls
				beforeOps, err := f.DB.Collection("project_domain_operations").CountDocuments(f.Ctx, bson.M{"domainId": d.ID})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = w.ProcessNext(f.Ctx, "after-deactivation", now); err != nil {
					t.Fatal(err)
				}
				afterOps, err := f.DB.Collection("project_domain_operations").CountDocuments(f.Ctx, bson.M{"domainId": d.ID})
				if err != nil {
					t.Fatal(err)
				}
				if p.attachCalls != beforeAttach || p.verifyCalls != beforeVerify || afterOps != beforeOps {
					t.Fatalf("inactive scope dispatched mutation: attach %d→%d verify %d→%d operations %d→%d", beforeAttach, p.attachCalls, beforeVerify, p.verifyCalls, beforeOps, afterOps)
				}
			})
		}
	}
}

func TestDomainActiveCheckAppliesDefiniteNegativeDespiteAnotherReadFailure(t *testing.T) {
	f, r, scope, d, p, _, w := domainWorkerFixture(t)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt.Add(time.Minute))
	now := d.CreatedAt.Add(2 * time.Minute)
	if _, err := r.SetPrimary(f.Ctx, models.DomainMutationInput{Scope: scope, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: now, Policy: w.config.Policy}); err != nil {
		t.Fatal(err)
	}
	p.dnsMisconfigured = true
	p.tlsUnavailable = true
	p.inspectError = &DomainProviderError{Code: "certificate_visibility_unavailable", Permanent: true}
	if _, err := r.QueueVerification(f.Ctx, models.DomainMutationInput{Scope: scope, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: now, Policy: w.config.Policy}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ProcessNext(f.Ctx, "check", now); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(f.Ctx, scope, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	var project models.Project
	if err = f.DB.Collection("projects").FindOne(f.Ctx, bson.M{"_id": scope.ProjectID}).Decode(&project); err != nil {
		t.Fatal(err)
	}
	if got.Status == "active" || got.DNS.Status != models.DomainPending || got.TLS.Status != models.DomainReady || !project.PrimaryDomainID.IsZero() {
		t.Fatalf("definite DNS failure was discarded with unavailable TLS read: %+v primary=%s", got, project.PrimaryDomainID.Hex())
	}
}

func TestDomainRemovalSlotWaitDoesNotConsumeProviderAttemptBudget(t *testing.T) {
	f, r, scope, d, p, _, w := domainWorkerFixture(t)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt)
	_, _ = w.ProcessNext(f.Ctx, "setup", d.CreatedAt.Add(time.Minute))
	w.config.Policy.MaxRemovalAttempts = 3
	w.config.Policy.ProviderConcurrency = 1
	now := d.CreatedAt.Add(2 * time.Minute)
	if _, err := r.BeginRemoval(f.Ctx, models.DomainMutationInput{Scope: scope, DomainID: d.ID, ActorID: primitive.NewObjectID(), Now: now, Policy: w.config.Policy}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.Collection("project_domain_provider_slots").InsertOne(f.Ctx, models.DomainProviderSlot{ID: "shared/0", DomainID: primitive.NewObjectID(), LeaseID: primitive.NewObjectID(), LeaseUntil: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	inspections := p.inspectCalls
	for i := 0; i < 6; i++ {
		if _, err := w.ProcessNext(f.Ctx, "waiting", now.Add(time.Duration(i)*2*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.Get(f.Ctx, scope, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.OperationState == "failed" || p.inspectCalls != inspections || p.detachCalls != 0 {
		t.Fatalf("slot waiting spent provider retries: state=%s inspections=%d→%d detach=%d", got.OperationState, inspections, p.inspectCalls, p.detachCalls)
	}
	if _, err = f.DB.Collection("project_domain_provider_slots").DeleteOne(f.Ctx, bson.M{"_id": "shared/0"}); err != nil {
		t.Fatal(err)
	}
	if _, err = w.ProcessNext(f.Ctx, "available", now.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Get(f.Ctx, scope, d.ID); !errors.Is(err, repositories.ErrDomainNotFound) || p.attached || p.detachCalls != 1 {
		t.Fatalf("settled slot wait could not finish cleanup: %v attached=%v detaches=%d", err, p.attached, p.detachCalls)
	}
}
