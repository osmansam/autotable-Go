package models

import "testing"

func TestPlanLimits(t *testing.T) {
	for key, want := range map[string]Plan{
		"":             {PlanStarter, "Starter", false, 0},
		"PRO":          {PlanStarter, "Starter", false, 0},
		PlanStarter:    {PlanStarter, "Starter", false, 0},
		PlanPro:        {PlanPro, "Pro", true, 30},
		PlanCorporate:  {PlanCorporate, "Corporate", true, 60},
		PlanEnterprise: {PlanEnterprise, "Enterprise", true, 180},
	} {
		if got := PlanFor(key); got != want {
			t.Errorf("PlanFor(%q) = %+v, want %+v", key, got, want)
		}
	}
}
