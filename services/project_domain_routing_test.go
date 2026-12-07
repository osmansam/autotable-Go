package services

import (
	"errors"
	"testing"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestDomainRuntimeCredentialHasExactTenantTargetBinding(t *testing.T) {
	tenant := primitive.NewObjectID()
	secret := "0123456789abcdef0123456789abcdef"
	t.Setenv("DOMAIN_ROUTING_TEST_KEY", secret)
	c := models.ProjectDomainConfig{Enabled: true, Targets: []models.DomainDeploymentTarget{{ID: "shared", TenantIDs: []primitive.ObjectID{tenant}}}, RuntimeCredentials: []models.DomainRuntimeCredential{{ID: "runtime", TargetID: "shared", TenantID: tenant, TokenEnv: "DOMAIN_ROUTING_TEST_KEY"}}}
	s := NewDomainRoutingService(nil, c)
	p, err := s.Authenticate(secret)
	if err != nil || p.TenantID != tenant || p.TargetID != "shared" {
		t.Fatalf("credential scope changed: %+v %v", p, err)
	}
	for _, invalid := range []string{"", secret + " ", "Bearer " + secret, "management.jwt.token"} {
		if _, err = s.Authenticate(invalid); !errors.Is(err, ErrDomainRuntimeUnauthorized) {
			t.Fatalf("accepted unrelated credential: %v", err)
		}
	}
	t.Setenv("DOMAIN_ROUTING_TEST_KEY", "fedcba9876543210fedcba9876543210")
	if _, err = s.Authenticate(secret); !errors.Is(err, ErrDomainRuntimeUnauthorized) {
		t.Fatal("revoked runtime secret still accepted")
	}
}
