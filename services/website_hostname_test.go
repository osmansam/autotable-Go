package services

import (
	"context"
	"github.com/osmansam/autotableGo/models"
	"strings"
	"testing"
)

func TestWebsiteAddressUsesTenantAndProjectWithinDNSLimits(t *testing.T) {
	s := NewDomainRoutingService(nil, models.ProjectDomainConfig{Enabled: true, Targets: []models.DomainDeploymentTarget{{ID: "sites", AllTenants: true, BaseDomains: []string{"sites.example.com"}}}})
	got, err := s.WebsiteURL("northwind", "store")
	if err != nil || got != "https://northwind--store.sites.example.com" {
		t.Fatalf("address=%q error=%v", got, err)
	}
	if got, err = s.WebsiteURL("ab", "store"); err != nil || got != "https://t--ab--store.sites.example.com" {
		t.Fatalf("two-character tenant address: %q %v", got, err)
	}
	for _, names := range [][2]string{{"north--wind", "store"}, {"northwind", "../store"}, {strings.Repeat("a", 50), strings.Repeat("b", 12)}} {
		if _, err = s.WebsiteURL(names[0], names[1]); err == nil {
			t.Fatalf("invalid DNS label accepted: %v", names)
		}
	}
	if _, err = s.WebsiteURL(strings.Repeat("a", 50), strings.Repeat("b", 11)); err != nil {
		t.Fatalf("63-character label rejected: %v", err)
	}
	if _, err = NewDomainRoutingService(nil, models.ProjectDomainConfig{}).WebsiteURL("northwind", "store"); err == nil {
		t.Fatal("unconfigured hosting advertised as ready")
	}
}

func TestWebsiteHostingReadinessReportsActionableSetupReason(t *testing.T) {
	var service *DomainRoutingService
	_, err := service.PrepareWebsiteURL(context.Background(), "northwind", "store")
	if err == nil {
		t.Fatal("unconfigured hosting accepted a website")
	}
	reason, ok := err.(interface{ HostingCode() string })
	if !ok || reason.HostingCode() != "website_hosting_not_configured" || !strings.Contains(err.Error(), "AUTOTABLE_DOMAINS_ENABLED") {
		t.Fatalf("setup failure is not actionable: %v", err)
	}
}
