package services

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net"
	"time"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/observability"
	"github.com/osmansam/autotableGo/repositories"
)

type DomainTXTResolver interface {
	LookupTXT(context.Context, string) ([]string, error)
}
type ProjectDomainWorker struct {
	repo     *repositories.ProjectDomainRepository
	provider DomainProvider
	dns      DomainTXTResolver
	config   models.ProjectDomainConfig
}

func NewProjectDomainWorker(repo *repositories.ProjectDomainRepository, provider DomainProvider, dns DomainTXTResolver, config models.ProjectDomainConfig) *ProjectDomainWorker {
	if dns == nil {
		dns = net.DefaultResolver
	}
	return &ProjectDomainWorker{repo: repo, provider: measuredDomainProvider{provider}, dns: dns, config: config}
}
func (w *ProjectDomainWorker) target(d models.ProjectDomain) (models.DomainDeploymentTarget, bool) {
	for _, target := range w.config.Targets {
		if target.ID == d.DeploymentTargetID {
			if target.AllTenants && !d.TenantID.IsZero() {
				return target, true
			}
			for _, tenant := range target.TenantIDs {
				if tenant == d.TenantID {
					return target, true
				}
			}
		}
	}
	return models.DomainDeploymentTarget{}, false
}
func (w *ProjectDomainWorker) mutation(ctx context.Context, j models.DomainJob, target models.DomainDeploymentTarget, kind string, now func() time.Time, call func() error) error {
	op, err := w.repo.RecordDispatch(ctx, models.DomainOperationInput{Job: j, Kind: kind, Now: now(), MaxConcurrent: w.config.Policy.ProviderConcurrency, TargetBinding: models.DomainTargetBinding(target)})
	if err != nil {
		return err
	}
	err = call()
	// A caller cancellation must not erase a known provider acknowledgement or
	// uncertainty. These writes are bounded, scoped to the existing operation.
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err != nil {
		var pe *DomainProviderError
		ambiguous := !errors.As(err, &pe) || pe.Ambiguous
		if ambiguous {
			if e := w.repo.MarkOperationAmbiguous(ackCtx, *op, j, now()); e != nil {
				return e
			}
			return repositories.ErrDomainQuarantined
		}
		if e := w.repo.ApplyOperationAcknowledgement(ackCtx, *op, false, now()); e != nil {
			return e
		}
		return err
	}
	return w.repo.ApplyOperationAcknowledgement(ackCtx, *op, true, now())
}
func (w *ProjectDomainWorker) ProcessNext(ctx context.Context, workerID string, now time.Time) (bool, error) {
	started := time.Now()
	clock := func() time.Time { return now.Add(time.Since(started)).UTC().Truncate(time.Millisecond) }
	if err := w.repo.ExpireUnverifiedClaims(ctx, clock()); err != nil {
		return false, err
	}
	j, err := w.repo.LeaseNext(ctx, workerID, clock())
	if err != nil || j == nil {
		return false, err
	}
	scope := models.DomainScope{TenantID: j.TenantID, ProjectID: j.ProjectID}
	d, err := w.repo.Get(ctx, scope, j.DomainID)
	if errors.Is(err, repositories.ErrDomainNotFound) {
		return true, w.repo.FinishJob(ctx, *j, "obsolete")
	}
	if err != nil {
		return true, err
	}
	jobOutcome := "success"
	defer func() { observability.RecordDomainJob(j.Kind, jobOutcome, now.Sub(j.DueAt)) }()

	if d.Version != j.Version {
		return true, w.repo.FinishJob(ctx, *j, "obsolete")
	}
	if d.OperationState == "quarantined" || d.OperationState == "reconciling" {
		jobOutcome = "quarantined"
		return true, w.repo.FinishJob(ctx, *j, "quarantined")
	}
	open, err := w.repo.PendingDomainOperations(ctx, d.ID)
	if err != nil {
		return true, err
	}
	if open > 0 {
		jobOutcome = "quarantined"
		return true, w.repo.QuarantineJob(ctx, *j, clock())
	}
	if w.config.WritePolicyInvalid && j.Kind != "remove" {
		return true, w.repo.RetryJob(ctx, *j, clock().Add(time.Minute))
	}
	target, ok := w.target(*d)
	if !ok {
		if j.Kind == "remove" {
			return true, w.removalFailure(ctx, *j, clock(), &DomainProviderError{Code: "deployment_target_unavailable", Permanent: true})
		}
		return true, w.finishCheck(ctx, *j, *d, models.ProviderDomainState{}, d.Ownership, clock(), &DomainProviderError{Code: "deployment_target_unavailable", Permanent: true})
	}
	if err = w.repo.CheckDomainTarget(ctx, target, "native"); err != nil {
		return true, w.repo.RetryJob(ctx, *j, clock().Add(time.Minute))
	}
	if j.Kind == "remove" && j.ProviderAttempts >= w.config.Policy.MaxRemovalAttempts {
		return true, w.removalFailure(ctx, *j, clock(), &DomainProviderError{Code: "provider_retry_exhausted", Permanent: true})
	}
	if j.Kind != "remove" && !j.Manual && (d.AutoCheckCount >= w.config.Policy.MaxAutoChecks || !clock().Before(d.AutoCheckDeadline)) {
		return true, w.finishCheck(ctx, *j, *d, models.ProviderDomainState{}, d.Ownership, clock(), nil)
	}
	slot, err := w.repo.AcquireProviderSlot(ctx, *j, target.ID, w.config.Policy.ProviderConcurrency, clock())
	if err != nil {
		var limited *repositories.DomainRateLimitError
		if errors.As(err, &limited) {
			return true, w.repo.RetryJob(ctx, *j, clock().Add(domainRetryDelay(j.Attempts)))
		}
		return true, err
	}
	workCtx, cancel := context.WithCancel(ctx)
	stop := make(chan struct{})
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-workCtx.Done():
				return
			case <-tick.C:
				if w.repo.RenewProviderLease(workCtx, *j, *slot, clock()) != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		cancel()
		<-renewed
		cleanup, c := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer c()
		_ = w.repo.ReleaseProviderSlot(cleanup, *slot)
	}()
	if j.Kind == "remove" {
		err = w.remove(workCtx, *j, *d, target, clock)
	} else {
		err = w.check(workCtx, *j, *d, target, clock)
	}
	if errors.Is(err, repositories.ErrDomainQuarantined) {
		jobOutcome = "quarantined"
	} else if err != nil {
		jobOutcome = "failed"
	}
	if errors.Is(err, repositories.ErrDomainVersion) || errors.Is(err, repositories.ErrDomainNotFound) || errors.Is(err, repositories.ErrDomainQuarantined) {
		return true, nil
	}
	return true, err
}
func domainRetryDelay(attempt int) time.Duration {
	delay := time.Second
	for i := 0; i < attempt && delay < time.Minute; i++ {
		delay *= 2
	}
	if delay > time.Minute {
		delay = time.Minute
	}
	return delay
}

func domainCheckDelay(base, cap time.Duration, sample func() int) time.Duration {
	percent := sample() - 10
	if percent < -10 {
		percent = -10
	}
	if percent > 10 {
		percent = 10
	}
	delay := base + base*time.Duration(percent)/100
	if delay > cap {
		delay = cap
	}
	return delay
}
func randomDomainCheckSample() int {
	n, err := rand.Int(rand.Reader, big.NewInt(21))
	if err != nil {
		return 10
	}
	return int(n.Int64())
}
func (w *ProjectDomainWorker) check(ctx context.Context, j models.DomainJob, d models.ProjectDomain, target models.DomainDeploymentTarget, now func() time.Time) error {
	var state models.ProviderDomainState
	var err error
	if d.AttachmentProvenance == "" && (j.Kind == "connect" || j.Kind == "check") {
		err = w.mutation(ctx, j, target, "attach", now, func() error { state, err = w.provider.Attach(ctx, target, d.Hostname); return err })
		if err != nil {
			return w.finishCheck(ctx, j, d, state, d.Ownership, now(), err)
		}
	}
	state, err = w.provider.Inspect(ctx, target, d.Hostname)
	if err != nil {
		return w.finishCheck(ctx, j, d, state, d.Ownership, now(), err)
	}
	ownership := d.Ownership
	// Initial connection supplies instructions immediately; the first ownership
	// check is durably scheduled rather than requiring the panel to stay open.
	if j.Kind != "connect" && ownership.Status != models.DomainReady {
		ownership = models.DomainObservation{Status: models.DomainPending, CheckedAt: now(), Source: "autotable.dns-txt"}
		dnsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		values, e := w.dns.LookupTXT(dnsCtx, d.Challenge.Name)
		cancel()
		if e == nil {
			for _, value := range values {
				if value == d.Challenge.Value {
					ownership.Status = models.DomainReady
					ownership.CheckedAt = now()
					break
				}
			}
		}
	}
	if ownership.Status == models.DomainReady && state.Attached && state.Ownership.Status != models.DomainReady {
		err = w.mutation(ctx, j, target, "verify", now, func() error { _, e := w.provider.Verify(ctx, target, d.Hostname); return e })
		if err != nil {
			return w.finishCheck(ctx, j, d, state, ownership, now(), err)
		}
		state, err = w.provider.Inspect(ctx, target, d.Hostname)
	}
	if err == nil && j.Kind == "reconcile" && ownership.Status == models.DomainReady && !state.Attached && (d.AttachmentProvenance == "created" || d.AttachmentProvenance == "adopted") {
		err = w.mutation(ctx, j, target, "attach", now, func() error { _, e := w.provider.Attach(ctx, target, d.Hostname); return e })
		if err == nil {
			state, err = w.provider.Inspect(ctx, target, d.Hostname)
		}
	}
	return w.finishCheck(ctx, j, d, state, ownership, now(), err)
}
func (w *ProjectDomainWorker) finishCheck(ctx context.Context, j models.DomainJob, d models.ProjectDomain, state models.ProviderDomainState, ownership models.DomainObservation, now time.Time, providerErr error) error {
	if errors.Is(providerErr, repositories.ErrDomainQuarantined) || errors.Is(providerErr, repositories.ErrDomainVersion) {
		return providerErr
	}
	result := models.DomainCheckResult{Job: j, State: state, Ownership: ownership, Now: now, Policy: w.config.Policy, CountAutomatic: j.Kind == "check" && !j.Manual && d.AutoCheckCount < w.config.Policy.MaxAutoChecks && now.Before(d.AutoCheckDeadline)}
	var pe *DomainProviderError
	if providerErr != nil {
		result.FailureCode = "provider_temporarily_unavailable"
		if errors.As(providerErr, &pe) {
			result.FailureCode = pe.Code
			result.Permanent = pe.Permanent
		}
	}
	count := d.AutoCheckCount
	if result.CountAutomatic {
		count++
	}
	if !result.Permanent {
		if next, ok := NextInitialDomainCheck(d.CreatedAt, now, count, w.config.Policy); ok {
			next = now.Add(domainCheckDelay(next.Sub(now), w.config.Policy.MaxCheckInterval, randomDomainCheckSample))
			if pe != nil && pe.RetryAfter > 0 && now.Add(pe.RetryAfter).After(next) {
				next = now.Add(pe.RetryAfter)
			}
			if next.Before(d.AutoCheckDeadline) {
				result.NextCheckAt = &next
			}
		}
	}
	if err := w.repo.FinishCheck(ctx, result); err != nil {
		return err
	}
	outcome := "pending"
	if result.Permanent {
		outcome = "failed"
	} else if result.FailureCode == "" && result.State.Attached && result.Ownership.Status == models.DomainReady && result.State.Ownership.Status == models.DomainReady && result.State.DNS.Status == models.DomainReady && result.State.TLS.Status == models.DomainReady && result.State.Routing.Status == models.DomainReady {
		outcome = "active"
	}
	observability.RecordDomainVerification(outcome)
	return nil
}
func (w *ProjectDomainWorker) remove(ctx context.Context, j models.DomainJob, d models.ProjectDomain, target models.DomainDeploymentTarget, now func() time.Time) error {
	current, err := w.repo.BeginRemovalProviderAttempt(ctx, j, now(), w.config.Policy.MaxRemovalAttempts)
	if err != nil {
		return err
	}
	j = current
	state, err := w.provider.Inspect(ctx, target, d.Hostname)
	if err != nil && !state.Attached {
		return w.removalFailure(ctx, j, now(), err)
	}
	if state.Attached {
		if d.AttachmentProvenance != "created" && d.AttachmentProvenance != "adopted" {
			return w.repo.QuarantineJob(ctx, j, now())
		}
		err = w.mutation(ctx, j, target, "detach", now, func() error { return w.provider.Detach(ctx, target, d.Hostname) })
		if err != nil {
			if errors.Is(err, repositories.ErrDomainQuarantined) || errors.Is(err, repositories.ErrDomainVersion) {
				return err
			}
			return w.removalFailure(ctx, j, now(), err)
		}
		state, err = w.provider.Inspect(ctx, target, d.Hostname)
		if err != nil || state.Attached {
			return w.removalFailure(ctx, j, now(), &DomainProviderError{Code: "provider_removal_pending"})
		}
	}
	return w.repo.ReleaseSettledClaim(ctx, j, now())
}

func (w *ProjectDomainWorker) removalFailure(ctx context.Context, j models.DomainJob, now time.Time, err error) error {
	code := "provider_temporarily_unavailable"
	terminal := j.ProviderAttempts >= w.config.Policy.MaxRemovalAttempts
	due := now.Add(domainRetryDelay(j.ProviderAttempts))
	var pe *DomainProviderError
	if errors.As(err, &pe) {
		code = pe.Code
		terminal = terminal || pe.Permanent
		if pe.RetryAfter > 0 && now.Add(pe.RetryAfter).After(due) {
			due = now.Add(pe.RetryAfter)
		}
	}
	return w.repo.RecordRemovalFailure(ctx, j, now, due, code, terminal)
}

// Start each leased job with the current clock, independent of earlier jobs'
// provider latency. The ticker controls wakeups, never persisted deadlines.
func processProjectDomainBatch(ctx context.Context, workerID string, process func(context.Context, string, time.Time) (bool, error), now func() time.Time) {
	for i := 0; i < 20 && ctx.Err() == nil; i++ {
		found, err := process(ctx, workerID, now().UTC())
		if err != nil || !found {
			return
		}
	}
}
func StartProjectDomainWorker(ctx context.Context, worker *ProjectDomainWorker, workerID string, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			processProjectDomainBatch(ctx, fmt.Sprintf("%s-domains", workerID), worker.ProcessNext, time.Now)
		}
	}
}
