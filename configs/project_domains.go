package configs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/osmansam/autotableGo/models"
)

func LoadProjectDomainConfig() (models.ProjectDomainConfig, error) {
	c := models.ProjectDomainConfig{Policy: models.DefaultDomainPolicy()}
	flag := strings.TrimSpace(os.Getenv("AUTOTABLE_DOMAINS_ENABLED"))
	if flag == "" || flag == "false" {
		return c, nil
	}
	if flag != "true" {
		return c, errors.New("AUTOTABLE_DOMAINS_ENABLED must be true or false")
	}
	c.Enabled = true
	decode := func(name string, target interface{}) error {
		d := json.NewDecoder(strings.NewReader(os.Getenv(name)))
		d.DisallowUnknownFields()
		if err := d.Decode(target); err != nil {
			return fmt.Errorf("invalid %s configuration", name)
		}
		var trailing interface{}
		if err := d.Decode(&trailing); err != io.EOF {
			return fmt.Errorf("extra JSON in %s", name)
		}
		return nil
	}
	if err := decode("AUTOTABLE_DOMAIN_TARGETS", &c.Targets); err != nil {
		return c, err
	}
	if err := decode("AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS", &c.RuntimeCredentials); err != nil {
		return c, err
	}
	if len(c.Targets) == 0 || len(c.RuntimeCredentials) == 0 {
		return c, errors.New("enabled domains require deployment targets and runtime credentials")
	}
	targets, tenants := map[string]models.DomainDeploymentTarget{}, map[string]bool{}
	for _, target := range c.Targets {
		if target.ID == "" || target.Provider != "vercel" || target.ProjectID == "" || target.TokenEnv == "" || (!target.AllTenants && len(target.TenantIDs) == 0) || len(target.BaseDomains) == 0 {
			return c, errors.New("invalid domain deployment target or missing provider credential")
		}
		if target.AllTenants && (len(c.Targets) != 1 || len(target.TenantIDs) != 0) {
			return c, errors.New("an all-tenant domain target must be the only target and omit tenantIds")
		}
		if _, duplicate := targets[target.ID]; duplicate {
			return c, errors.New("duplicate domain deployment target")
		}
		targets[target.ID] = target
		for _, tenant := range target.TenantIDs {
			if tenant.IsZero() || tenants[tenant.Hex()] {
				return c, errors.New("each domain tenant must have one unambiguous deployment target")
			}
			tenants[tenant.Hex()] = true
		}
		for _, base := range target.BaseDomains {
			if base == "" || strings.ContainsAny(base, "/:@* ") {
				return c, errors.New("invalid platform base domain")
			}
		}
	}
	ids, secrets := map[string]bool{}, map[string]bool{}
	for _, credential := range c.RuntimeCredentials {
		target, ok := targets[credential.TargetID]
		allowed := target.AllTenants && (credential.AllTenants || !credential.TenantID.IsZero())
		if credential.AllTenants && !target.AllTenants {
			return c, errors.New("shared runtime requires an all-tenant target")
		}
		if !credential.AllTenants && credential.TenantID.IsZero() {
			return c, errors.New("tenant runtime requires tenantId")
		}
		for _, id := range target.TenantIDs {
			if id == credential.TenantID {
				allowed = true
			}
		}
		secret := os.Getenv(credential.TokenEnv)
		if !ok || !allowed || credential.ID == "" || ids[credential.ID] || len(secret) < 32 || secrets[secret] {
			return c, errors.New("invalid runtime domain credential binding or secret")
		}
		ids[credential.ID], secrets[secret] = true, true
	}
	policy, err := LoadProjectDomainPolicy()
	if err != nil {
		c.WritePolicyInvalid = true
		c.Policy = models.DefaultDomainPolicy()
		return c, err
	}
	c.Policy = policy
	return c, nil
}

// Operator recovery uses the same deployment policy while the application
// feature/runtime credential configuration is still disabled for migration.
func LoadProjectDomainPolicy() (models.DomainPolicy, error) {
	policy := models.DefaultDomainPolicy()
	for name, value := range map[string]*int{
		"MAX_UNVERIFIED_PROJECT": &policy.MaxUnverifiedProject, "MAX_UNVERIFIED_TENANT": &policy.MaxUnverifiedTenant,
		"MAX_DOMAINS_PROJECT": &policy.MaxDomainsProject, "MAX_DOMAINS_TENANT": &policy.MaxDomainsTenant,
		"CREATE_PROJECT_HOUR": &policy.CreateProjectHour, "CREATE_TENANT_HOUR": &policy.CreateTenantHour,
		"VERIFY_PROJECT_HOUR": &policy.VerifyProjectHour, "VERIFY_TENANT_HOUR": &policy.VerifyTenantHour,
		"MAX_AUTO_CHECKS": &policy.MaxAutoChecks, "PROVIDER_CONCURRENCY": &policy.ProviderConcurrency,
		"MAX_REMOVAL_ATTEMPTS": &policy.MaxRemovalAttempts,
	} {
		raw := os.Getenv("AUTOTABLE_DOMAIN_" + name)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return policy, fmt.Errorf("AUTOTABLE_DOMAIN_%s must be a positive integer", name)
		}
		*value = n
	}
	for name, value := range map[string]*time.Duration{
		"RESERVATION_LIFETIME": &policy.ReservationLifetime, "VERIFY_COOLDOWN": &policy.VerifyCooldown,
		"INITIAL_CHECK_INTERVAL": &policy.InitialCheckInterval, "MAX_CHECK_INTERVAL": &policy.MaxCheckInterval, "AUTO_CHECK_WINDOW": &policy.AutoCheckWindow,
	} {
		raw := os.Getenv("AUTOTABLE_DOMAIN_" + name)
		if raw == "" {
			continue
		}
		duration, err := time.ParseDuration(raw)
		if err != nil || duration <= 0 {
			return policy, fmt.Errorf("AUTOTABLE_DOMAIN_%s must be a positive duration", name)
		}
		*value = duration
	}
	if policy.MaxDomainsProject > models.MaxProjectDomainAliases {
		return policy, errors.New("project domain allowance exceeds supported routing cardinality")
	}
	if policy.ProviderConcurrency > 100 || policy.InitialCheckInterval > policy.MaxCheckInterval {
		return policy, errors.New("invalid provider concurrency or initial domain check interval")
	}
	return policy, nil
}
