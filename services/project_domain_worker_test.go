package services

import (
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
