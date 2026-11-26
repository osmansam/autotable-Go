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
		if target.ID == "" || target.Provider != "vercel" || target.ProjectID == "" || target.TokenEnv == "" || len(target.TenantIDs) == 0 || len(target.BaseDomains) == 0 {
			return c, errors.New("invalid domain deployment target or missing provider credential")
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
		allowed := false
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
	invalidPolicy := func(err error) (models.ProjectDomainConfig, error) {
		c.WritePolicyInvalid = true
		c.Policy = models.DefaultDomainPolicy()
		return c, err
	}
	for name, value := range map[string]*int{
		"MAX_UNVERIFIED_PROJECT": &c.Policy.MaxUnverifiedProject, "MAX_UNVERIFIED_TENANT": &c.Policy.MaxUnverifiedTenant,
		"MAX_DOMAINS_PROJECT": &c.Policy.MaxDomainsProject, "MAX_DOMAINS_TENANT": &c.Policy.MaxDomainsTenant,
		"CREATE_PROJECT_HOUR": &c.Policy.CreateProjectHour, "CREATE_TENANT_HOUR": &c.Policy.CreateTenantHour,
		"VERIFY_PROJECT_HOUR": &c.Policy.VerifyProjectHour, "VERIFY_TENANT_HOUR": &c.Policy.VerifyTenantHour,
		"MAX_AUTO_CHECKS": &c.Policy.MaxAutoChecks, "PROVIDER_CONCURRENCY": &c.Policy.ProviderConcurrency,
		"MAX_REMOVAL_ATTEMPTS": &c.Policy.MaxRemovalAttempts,
	} {
		raw := os.Getenv("AUTOTABLE_DOMAIN_" + name)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return invalidPolicy(fmt.Errorf("AUTOTABLE_DOMAIN_%s must be a positive integer", name))
		}
		*value = n
	}
	for name, value := range map[string]*time.Duration{
		"RESERVATION_LIFETIME": &c.Policy.ReservationLifetime, "VERIFY_COOLDOWN": &c.Policy.VerifyCooldown,
		"INITIAL_CHECK_INTERVAL": &c.Policy.InitialCheckInterval, "MAX_CHECK_INTERVAL": &c.Policy.MaxCheckInterval, "AUTO_CHECK_WINDOW": &c.Policy.AutoCheckWindow,
	} {
		raw := os.Getenv("AUTOTABLE_DOMAIN_" + name)
		if raw == "" {
			continue
		}
		duration, err := time.ParseDuration(raw)
		if err != nil || duration <= 0 {
			return invalidPolicy(fmt.Errorf("AUTOTABLE_DOMAIN_%s must be a positive duration", name))
		}
		*value = duration
	}
	if c.Policy.ProviderConcurrency > 100 || c.Policy.InitialCheckInterval > c.Policy.MaxCheckInterval {
		return invalidPolicy(errors.New("invalid provider concurrency or initial domain check interval"))
	}
	return c, nil
}
