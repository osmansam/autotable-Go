package models

const (
	PlanStarter    = "starter"
	PlanPro        = "pro"
	PlanCorporate  = "corporate"
	PlanEnterprise = "enterprise"
)

// Unlimited marks a limit that is never reached. It is not zero, so a limit
// someone forgets to set allows nothing instead of everything.
const Unlimited = -1

// PlanLimits are workspace totals. They are measured and shown but do not block
// anything yet.
type PlanLimits struct {
	Projects int64 `json:"projects"`
	// Builders are people who can change a project; viewers and app users are free.
	Builders int64 `json:"builders"`
	// Records exclude app users and roles.
	Records int64 `json:"records"`
	// WebsiteAI is the number of website AI requests in a calendar month (UTC).
	WebsiteAI int64 `json:"websiteAi"`
}

// Plan lists what a workspace's subscription includes. Basic (OIDC) SSO is part
// of every plan, so it has no entry here.
type Plan struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	MFA  bool   `json:"mfa"`
	// HistoryDays is how far back record history can be read; 0 means not
	// included. It cannot exceed the audit retention in configs (180 days).
	HistoryDays int        `json:"historyDays"`
	Limits      PlanLimits `json:"limits"`
}

var plans = map[string]Plan{
	PlanStarter:    {Key: PlanStarter, Name: "Starter", Limits: PlanLimits{Projects: 3, Builders: 1, Records: 20_000, WebsiteAI: 25}},
	PlanPro:        {Key: PlanPro, Name: "Pro", MFA: true, HistoryDays: 30, Limits: PlanLimits{Projects: 10, Builders: 5, Records: 50_000, WebsiteAI: 100}},
	PlanCorporate:  {Key: PlanCorporate, Name: "Corporate", MFA: true, HistoryDays: 60, Limits: PlanLimits{Projects: Unlimited, Builders: 20, Records: 250_000, WebsiteAI: 300}},
	PlanEnterprise: {Key: PlanEnterprise, Name: "Enterprise", MFA: true, HistoryDays: 180, Limits: PlanLimits{Projects: Unlimited, Builders: Unlimited, Records: Unlimited, WebsiteAI: Unlimited}},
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
