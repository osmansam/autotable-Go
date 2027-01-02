package models

import "testing"

func TestPlanLimits(t *testing.T) {
	starter := PlanLimits{Projects: 3, Builders: 1, Records: 20_000, WebsiteAI: 25}
	for key, want := range map[string]Plan{
		"":             {PlanStarter, "Starter", false, 0, starter},
		"PRO":          {PlanStarter, "Starter", false, 0, starter},
		PlanStarter:    {PlanStarter, "Starter", false, 0, starter},
		PlanPro:        {PlanPro, "Pro", true, 30, PlanLimits{10, 5, 50_000, 100}},
		PlanCorporate:  {PlanCorporate, "Corporate", true, 60, PlanLimits{Unlimited, 20, 250_000, 300}},
		PlanEnterprise: {PlanEnterprise, "Enterprise", true, 180, PlanLimits{Unlimited, Unlimited, Unlimited, Unlimited}},
	} {
		if got := PlanFor(key); got != want {
			t.Errorf("PlanFor(%q) = %+v, want %+v", key, got, want)
		}
	}
}
