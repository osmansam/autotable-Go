package observability

import (
	"testing"
	"time"
)

func TestDomainMetricsBoundLabelsAndExposeReleaseSignals(t *testing.T) {
	RecordDomainResolve("resolve", "success", 5, time.Millisecond)
	RecordDomainResolve("private.example.test", "Bearer-secret", 1, time.Millisecond)
	RecordDomainVerification("active")
	RecordDomainProvider("attach", "retry", time.Second)
	RecordDomainJob("check", "quarantined", time.Second)
	metrics, err := Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, family := range metrics {
		names[family.GetName()] = true
		if len(family.GetName()) < 7 || family.GetName()[:7] != "domain_" {
			continue
		}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetValue() == "private.example.test" || label.GetValue() == "Bearer-secret" {
					t.Fatal("unbounded domain metric label")
				}
			}
		}
	}
	for _, name := range []string{"domain_resolver_duration_seconds", "domain_resolver_queries", "domain_provider_duration_seconds", "domain_verifications_total", "domain_jobs_total", "domain_job_due_delay_seconds"} {
		if !names[name] {
			t.Errorf("missing %s", name)
		}
	}
}
