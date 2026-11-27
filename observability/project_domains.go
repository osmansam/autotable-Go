package observability

import (
	"github.com/prometheus/client_golang/prometheus"
	"time"
)

var domainResolverDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "domain_resolver_duration_seconds", Help: "Uncached native routing request duration.", Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1}}, []string{"kind", "outcome"})
var domainResolverQueries = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "domain_resolver_queries", Help: "Explicit native routing database queries per request.", Buckets: []float64{1, 2, 3, 4, 5, 6, 8}}, []string{"kind"})
var domainProviderDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "domain_provider_duration_seconds", Help: "Domain provider request latency and outcome.", Buckets: prometheus.DefBuckets}, []string{"operation", "outcome"})
var domainJobs = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "domain_jobs_total", Help: "Domain work and ambiguity/quarantine outcomes."}, []string{"kind", "outcome"})
var domainJobDelay = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "domain_job_due_delay_seconds", Help: "Delay between a domain job becoming due and being leased.", Buckets: []float64{0, 1, 5, 30, 60, 300, 1800, 3600}}, []string{"kind"})

var domainVerifications = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "domain_verifications_total", Help: "Persisted domain readiness check outcomes."}, []string{"outcome"})

func RecordDomainVerification(outcome string) {
	domainVerifications.WithLabelValues(domainLabel(outcome, "active", "pending", "failed")).Inc()
}
func init() {
	Registry.MustRegister(domainVerifications, domainResolverDuration, domainResolverQueries, domainProviderDuration, domainJobs, domainJobDelay)
}
func domainLabel(value string, allowed ...string) string {
	for _, v := range allowed {
		if value == v {
			return v
		}
	}
	return "other"
}
func RecordDomainResolve(kind, outcome string, queries int, duration time.Duration) {
	kind = domainLabel(kind, "resolve", "project")
	outcome = domainLabel(outcome, "success", "not_found", "unauthorized", "unavailable")
	domainResolverDuration.WithLabelValues(kind, outcome).Observe(duration.Seconds())
	domainResolverQueries.WithLabelValues(kind).Observe(float64(queries))
}
func RecordDomainProvider(operation, outcome string, duration time.Duration) {
	domainProviderDuration.WithLabelValues(domainLabel(operation, "attach", "inspect", "verify", "detach"), domainLabel(outcome, "success", "retry", "permanent", "ambiguous")).Observe(duration.Seconds())
}
func RecordDomainJob(kind, outcome string, delay time.Duration) {
	kind = domainLabel(kind, "connect", "check", "reconcile", "remove")
	domainJobs.WithLabelValues(kind, domainLabel(outcome, "success", "failed", "quarantined", "pending", "active")).Inc()
	if delay < 0 {
		delay = 0
	}
	domainJobDelay.WithLabelValues(kind).Observe(delay.Seconds())
}
