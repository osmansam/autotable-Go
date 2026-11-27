package configs

import "testing"

func TestDomainOperatorPolicyLoadsWithoutEnablingRuntimeOrProviderBindings(t *testing.T) {
	t.Setenv("AUTOTABLE_DOMAINS_ENABLED", "false")
	t.Setenv("AUTOTABLE_DOMAIN_TARGETS", "")
	t.Setenv("AUTOTABLE_DOMAIN_MAX_DOMAINS_PROJECT", "7")
	policy, err := LoadProjectDomainPolicy()
	if err != nil || policy.MaxDomainsProject != 7 {
		t.Fatalf("operator policy: %+v %v", policy, err)
	}
	t.Setenv("AUTOTABLE_DOMAIN_MAX_DOMAINS_PROJECT", "0")
	if _, err = LoadProjectDomainPolicy(); err == nil {
		t.Fatal("operator recovery bypassed invalid deployment policy")
	}
}

func TestDomainPolicyRejectsProjectAliasCeilingOverflow(t *testing.T) {
	t.Setenv("AUTOTABLE_DOMAIN_MAX_DOMAINS_PROJECT", "10001")
	if _, err := LoadProjectDomainPolicy(); err == nil {
		t.Fatal("project allowance exceeded the supported routing cardinality")
	}
}
