package models

import "testing"

func TestDomainAuthorityTargetBindingIsStableAndCannotRetarget(t *testing.T) {
	a := DomainDeploymentTarget{ID: "website", Provider: "vercel", ProjectID: "prj_one", TeamID: "team_one", TokenEnv: "OLD_TOKEN", BaseDomains: []string{"b.example.com", "a.example.com"}}
	b := a
	b.TokenEnv = "ROTATED_TOKEN"
	b.BaseDomains = []string{"a.example.com", "b.example.com"}
	if DomainTargetBinding(a) == "" || DomainTargetBinding(a) != DomainTargetBinding(b) {
		t.Fatal("credential rotation or list ordering changed physical binding")
	}
	for _, change := range []func(*DomainDeploymentTarget){func(t *DomainDeploymentTarget) { t.ProjectID = "prj_other" }, func(t *DomainDeploymentTarget) { t.TeamID = "team_other" }, func(t *DomainDeploymentTarget) { t.BaseDomains = []string{"other.example.com"} }} {
		b = a
		change(&b)
		if DomainTargetBinding(a) == DomainTargetBinding(b) {
			t.Fatal("target retargeting retained old binding")
		}
	}
}
