package domainmigration

import (
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"testing"
)

func TestSharedTargetPreflightCoversAllTenantScopes(t *testing.T) {
	target := models.DomainDeploymentTarget{ID: "sites", Provider: "vercel", ProjectID: "prj_sites", TokenEnv: "PROVIDER", AllTenants: true, BaseDomains: []string{"sites.example.com"}}
	if err := validateTarget(target); err != nil {
		t.Fatalf("shared deployment cannot initialize native authority: %v", err)
	}
	if !allowedTenant(target, primitive.NewObjectID()) {
		t.Fatal("new tenant absent from shared authority inventory")
	}
	if allowedTenant(target, primitive.NilObjectID) {
		t.Fatal("empty ownership accepted")
	}
}
