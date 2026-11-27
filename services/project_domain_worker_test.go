package services

import (
	"context"
	"testing"
	"time"
)

func TestDomainAutomaticJitterStaysBounded(t *testing.T) {
	for _, tc := range []struct {
		base, cap time.Duration
		sample    int
		want      time.Duration
	}{
		{30 * time.Second, 30 * time.Minute, 0, 27 * time.Second},
		{30 * time.Second, 30 * time.Minute, 10, 30 * time.Second},
		{30 * time.Second, 30 * time.Minute, 20, 33 * time.Second},
		{30 * time.Minute, 30 * time.Minute, 20, 30 * time.Minute},
	} {
		if got := domainCheckDelay(tc.base, tc.cap, func() int { return tc.sample }); got != tc.want {
			t.Errorf("sample %d: %v want %v", tc.sample, got, tc.want)
		}
	}
}

func TestDomainWorkerBatchStartsEachLeaseAtCurrentTime(t *testing.T) {
	start := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	clock := start
	seen := []time.Time{}
	processProjectDomainBatch(context.Background(), "worker", func(_ context.Context, _ string, at time.Time) (bool, error) {
		seen = append(seen, at)
		// A previous provider request can consume an entire lease interval.
		clock = clock.Add(45 * time.Second)
		return len(seen) < 3, nil
	}, func() time.Time { return clock })
	if len(seen) != 3 || !seen[1].Equal(start.Add(45*time.Second)) || !seen[2].Equal(start.Add(90*time.Second)) {
		t.Fatalf("new jobs inherited the earlier batch tick: %v", seen)
	}
}
