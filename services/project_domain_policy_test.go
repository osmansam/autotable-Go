package services

import (
	"testing"
	"time"

	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Rejecting or failing to canonicalize these values would permit conflicting
// claims or route a reserved platform hostname as a customer's domain.
func TestDomainHostnameCanonicalClaims(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{" WWW.Example.COM. ", "www.example.com"},
		{"bücher.example", "xn--bcher-kva.example"},
		{"XN--BCHER-KVA.EXAMPLE", "xn--bcher-kva.example"},
	} {
		got, err := NormalizeDomainHostname(tc.input, []string{"fastdesign.autoapi.org"})
		if err != nil || got != tc.want {
			t.Errorf("%q: got %q, %v; want %q", tc.input, got, err, tc.want)
		}
	}
	for _, input := range []string{"", "https://example.com", "example.com/path", "example.com:443", "*.example.com", "example.com..", "a..com", "-a.com", "a-.com", "localhost", "foo.localhost", "127.0.0.1", "[::1]", "a.com?x=1", "a.com#x", "a@b.com", "a.com\\x", "a .com", "fastdesign.autoapi.org", "project.fastdesign.autoapi.org", "a.com\n.invalid"} {
		if got, err := NormalizeDomainHostname(input, []string{"fastdesign.autoapi.org"}); err == nil {
			t.Errorf("accepted unsafe hostname %q as %q", input, got)
		}
	}
}

func TestDomainChallengeGenerationsDoNotReuseProof(t *testing.T) {
	scope := models.DomainScope{TenantID: primitive.NewObjectID(), ProjectID: primitive.NewObjectID()}
	id := primitive.NewObjectID()
	a, err := NewDomainChallenge(scope, id, 1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewDomainChallenge(scope, id, 2)
	if err != nil {
		t.Fatal(err)
	}
	if a.Type != "TXT" || a.Value == b.Value || len(a.Value) < 43 {
		t.Fatalf("weak or reused proof: %+v %+v", a, b)
	}
	if _, err := NewDomainChallenge(models.DomainScope{}, id, 1); err == nil {
		t.Fatal("challenge issued without ownership scope")
	}
}

func TestDomainScheduleStopsWithoutRenewingBudget(t *testing.T) {
	created := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	p := models.DefaultDomainPolicy()
	for _, tc := range []struct {
		count         int
		elapsed, wait time.Duration
		ok            bool
	}{
		{0, 0, 30 * time.Second, true}, {1, time.Minute, time.Minute, true},
		{10, time.Hour, 30 * time.Minute, true}, {160, time.Hour, 0, false},
		{2, 72 * time.Hour, 0, false}, {2, 72*time.Hour - time.Minute, 0, false},
	} {
		now := created.Add(tc.elapsed)
		next, ok := NextInitialDomainCheck(created, now, tc.count, p)
		if ok != tc.ok || (ok && next.Sub(now) != tc.wait) {
			t.Errorf("%+v: got next=%v ok=%v", tc, next, ok)
		}
	}
}

func TestDomainConfigDormantAndValidatesTargetScope(t *testing.T) {
	t.Setenv("AUTOTABLE_DOMAINS_ENABLED", "false")
	t.Setenv("AUTOTABLE_DOMAIN_TARGETS", "invalid-but-unused")
	c, err := configs.LoadProjectDomainConfig()
	if err != nil || c.Enabled {
		t.Fatalf("disabled service must stay dormant: %+v %v", c, err)
	}
	t.Setenv("AUTOTABLE_DOMAINS_ENABLED", "true")
	if _, err := configs.LoadProjectDomainConfig(); err == nil {
		t.Fatal("malformed target configuration accepted")
	}
	t.Setenv("AUTOTABLE_DOMAIN_TARGETS", `[{"id":"shared","provider":"vercel","projectId":"prj_test","tokenEnv":"DOMAIN_TEST_PROVIDER_TOKEN","tenantIds":["507f1f77bcf86cd799439011"],"baseDomains":["sites.example.com"]}]`)
	t.Setenv("DOMAIN_TEST_PROVIDER_TOKEN", "test-provider-secret")
	t.Setenv("AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS", `[{"id":"runtime","targetId":"shared","tenantId":"507f1f77bcf86cd799439011","tokenEnv":"DOMAIN_TEST_RUNTIME_TOKEN"}]`)
	t.Setenv("DOMAIN_TEST_RUNTIME_TOKEN", "0123456789abcdef0123456789abcdef")
	c, err = configs.LoadProjectDomainConfig()
	if err != nil || len(c.Targets) != 1 {
		t.Fatalf("valid configuration rejected: %v", err)
	}
	validTargets := `[{"id":"shared","provider":"vercel","projectId":"prj_test","tokenEnv":"DOMAIN_TEST_PROVIDER_TOKEN","tenantIds":["507f1f77bcf86cd799439011"],"baseDomains":["sites.example.com"]}]`
	t.Setenv("AUTOTABLE_DOMAIN_TARGETS", validTargets+" invalid trailing data")
	if _, err := configs.LoadProjectDomainConfig(); err == nil {
		t.Fatal("invalid trailing JSON configuration accepted")
	}
	t.Setenv("AUTOTABLE_DOMAIN_TARGETS", validTargets)
	t.Setenv("AUTOTABLE_DOMAIN_MAX_UNVERIFIED_PROJECT", "0")
	badPolicy, err := configs.LoadProjectDomainConfig()
	if err == nil {
		t.Fatal("zero abuse limit accepted")
	}
	if !badPolicy.WritePolicyInvalid || len(badPolicy.RuntimeCredentials) != 1 {
		t.Fatal("invalid write policy discarded existing runtime routing bindings")
	}
	t.Setenv("AUTOTABLE_DOMAIN_MAX_UNVERIFIED_PROJECT", "5")
	t.Setenv("AUTOTABLE_DOMAIN_RESERVATION_LIFETIME", "48h")
	custom, err := configs.LoadProjectDomainConfig()
	if err != nil || custom.Policy.ReservationLifetime != 48*time.Hour {
		t.Fatalf("reservation policy is not configurable: %+v %v", custom.Policy, err)
	}
	t.Setenv("DOMAIN_TEST_PROVIDER_TOKEN", "")
	readOnly, err := configs.LoadProjectDomainConfig()
	if err != nil || len(readOnly.RuntimeCredentials) != 1 {
		t.Fatalf("missing provider control-plane credential disabled existing runtime routing: %v", err)
	}
}
