package ozmishowratelimit

import (
	"testing"
	"time"
)

func TestPublicReportFixedPolicy(t *testing.T) {
	policy, ok := DefaultPolicies()["public-report"]
	if !ok || policy.Max != 20 || policy.Window != time.Minute {
		t.Fatalf("public-report policy = %#v, found=%v; want 20 per minute", policy, ok)
	}
	if _, ok := DefaultPolicies()["contact"]; ok {
		t.Fatal("contact policy is deferred")
	}
}

func TestPublicReportGatewayBudget(t *testing.T) {
	server, client, cfg := setup(t)
	app := testApp(t, cfg, client)
	for i := 0; i < 20; i++ {
		if status, result := call(t, app, body("public-report"), testSecret); status != 200 || !result.Allowed {
			t.Fatalf("attempt %d: status %d, result %+v", i+1, status, result)
		}
	}
	if status, result := call(t, app, body("public-report"), testSecret); status != 429 || result.Allowed || result.RetryAfterSeconds != 60 {
		t.Fatalf("exhausted budget: status %d, result %+v", status, result)
	}
	server.FastForward(time.Minute)
	if status, result := call(t, app, body("public-report"), testSecret); status != 200 || !result.Allowed {
		t.Fatalf("renewed budget: status %d, result %+v", status, result)
	}
}
