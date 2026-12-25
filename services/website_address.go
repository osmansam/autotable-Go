package services

import (
	"context"
	"errors"
	"github.com/osmansam/autotableGo/models"
	"os"
	"strings"
)

// platformWebsiteLabel is reversible without confusing a real tenant name with
// the short-tenant escape. IDNA reserves hyphens in positions three and four.
func platformWebsiteLabel(tenant, project string) (string, error) {
	if !runtimeProjectLabel.MatchString(tenant) || !runtimeProjectLabel.MatchString(project) || strings.Contains(tenant, "--") || strings.Contains(project, "--") {
		return "", ErrDomainInvalid
	}
	label := tenant + "--" + project
	if len(tenant) == 2 {
		label = "t--" + label
	}
	if len(label) > 63 {
		return "", ErrDomainInvalid
	}
	return label, nil
}

// WebsiteURL derives an address from the operator-configured shared target.
func (s *DomainRoutingService) WebsiteURL(tenant, project string) (string, error) {
	if s == nil || !s.config.Enabled {
		return "", websiteHostingFailure("website_hosting_not_configured", "Shared website hosting is not initialized on the backend. Configure AUTOTABLE_DOMAINS_ENABLED, AUTOTABLE_DOMAIN_TARGETS and AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS, then restart the backend.")
	}
	label, err := platformWebsiteLabel(tenant, project)
	if err != nil {
		return "", err
	}
	for _, target := range s.config.Targets {
		if !target.AllTenants || len(target.BaseDomains) == 0 {
			continue
		}
		host, e := NormalizeDomainHostname(label+"."+target.BaseDomains[0], nil)
		if e != nil {
			return "", ErrDomainInvalid
		}
		return "https://" + host, nil
	}
	return "", websiteHostingFailure("website_shared_target_missing", "Configure a shared website deployment target with allTenants=true in AUTOTABLE_DOMAIN_TARGETS.")
}

// PrepareWebsiteURL refuses to advertise a site until its resolver credential
// and current native authority can actually serve that shared deployment.
func (s *DomainRoutingService) PrepareWebsiteURL(ctx context.Context, tenant, project string) (string, error) {
	url, err := s.WebsiteURL(tenant, project)
	if err != nil {
		return "", err
	}
	for _, credential := range s.config.RuntimeCredentials {
		if !credential.AllTenants || len(os.Getenv(credential.TokenEnv)) < 32 {
			continue
		}
		principal := models.DomainRuntimePrincipal{TenantID: credential.TenantID, TargetID: credential.TargetID, AllTenants: true}
		if !s.allowed(principal) {
			continue
		}
		if err = s.authority(ctx, principal); err != nil {
			if errors.Is(err, ErrDomainUnavailable) {
				return "", websiteHostingFailure("website_native_authority_not_ready", "Shared website hosting is waiting for native domain activation. Complete the target's reviewed domain migration and cutover before creating websites.")
			}
			return "", websiteHostingFailure("website_hosting_unavailable", "Shared website hosting is temporarily unavailable. Retry after the backend domain service recovers.")
		}
		return url, nil
	}
	return "", websiteHostingFailure("website_shared_runtime_missing", "Configure an allTenants=true runtime credential in AUTOTABLE_DOMAIN_RUNTIME_CREDENTIALS and its server-side token of at least 32 characters.")
}
