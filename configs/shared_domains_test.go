package configs

import (
	"testing"
)

func TestSharedDomainConfigurationRequiresExplicitTargetScope(t *testing.T) {
	t.Setenv("AUTOTABLE_DOMAINS_ENABLED", "true")
	t.Setenv("SHARED_TEST_TOKEN", "shared-test-token-at-least-thirty-two-characters")
	t.Setenv("AUTOTABLE_DOMAIN_TARGETS", `[{"id":"sites","provider":"vercel","projectId":"prj_sites","tokenEnv":"PROVIDER_TOKEN","allTenants":true,"baseDomains":["sites.example.com"]}]`)
	t.Setenv("AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS", `[{"id":"sites-runtime","targetId":"sites","allTenants":true,"tokenEnv":"SHARED_TEST_TOKEN"}]`)
	if _, err := LoadProjectDomainConfig(); err != nil {
		t.Fatalf("shared website target rejected: %v", err)
	}
	t.Setenv("AUTOTABLE_DOMAIN_TARGETS", `[{"id":"sites","provider":"vercel","projectId":"prj_sites","tokenEnv":"PROVIDER_TOKEN","tenantIds":["111111111111111111111111"],"baseDomains":["sites.example.com"]}]`)
	if _, err := LoadProjectDomainConfig(); err == nil {
		t.Fatal("shared credential broadened a tenant-only target")
	}
}

func TestSharedDomainTargetsCannotOverlap(t *testing.T) {
	t.Setenv("AUTOTABLE_DOMAINS_ENABLED", "true")
	t.Setenv("SHARED_TEST_TOKEN", "shared-test-token-at-least-thirty-two-characters")
	t.Setenv("AUTOTABLE_DOMAIN_TARGETS", `[{"id":"one","provider":"vercel","projectId":"prj_one","tokenEnv":"PROVIDER","allTenants":true,"baseDomains":["sites.example.com"]},{"id":"two","provider":"vercel","projectId":"prj_two","tokenEnv":"PROVIDER","allTenants":true,"baseDomains":["other.example.com"]}]`)
	t.Setenv("AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS", `[{"id":"runtime","targetId":"one","allTenants":true,"tokenEnv":"SHARED_TEST_TOKEN"}]`)
	if _, err := LoadProjectDomainConfig(); err == nil {
		t.Fatal("overlapping all-tenant targets accepted")
	}
}
