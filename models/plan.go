package models

const (
	PlanStarter    = "starter"
	PlanPro        = "pro"
	PlanCorporate  = "corporate"
	PlanEnterprise = "enterprise"
)

// Plan lists what a workspace's subscription includes. Basic (OIDC) SSO is part
// of every plan, so it has no entry here.
type Plan struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	MFA  bool   `json:"mfa"`
	// HistoryDays is how far back record history can be read; 0 means not
	// included. It cannot exceed the audit retention in configs (180 days).
	HistoryDays int `json:"historyDays"`
}

var plans = map[string]Plan{
	PlanStarter:    {Key: PlanStarter, Name: "Starter"},
	PlanPro:        {Key: PlanPro, Name: "Pro", MFA: true, HistoryDays: 30},
	PlanCorporate:  {Key: PlanCorporate, Name: "Corporate", MFA: true, HistoryDays: 60},
	PlanEnterprise: {Key: PlanEnterprise, Name: "Enterprise", MFA: true, HistoryDays: 180},
}

func ValidPlan(key string) bool {
	_, ok := plans[key]
	return ok
}

// PlanFor treats a missing or unrecognized plan as Starter.
func PlanFor(key string) Plan {
	if plan, ok := plans[key]; ok {
		return plan
	}
	return plans[PlanStarter]
}
