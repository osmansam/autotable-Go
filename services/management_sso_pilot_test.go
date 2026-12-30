//go:build integration

package services

import (
	"crypto/x509"
	"testing"
)

func TestPilotProviderCannotTargetNonLoopbackInfrastructure(t *testing.T) {
	for _, address := range []string{"8.8.8.8:443", "localhost:8443", "127.0.0.1", "10.0.0.1:8443"} {
		if _, err := NewLoopbackPilotSSOService(nil, SSOSettings{}, address, x509.NewCertPool()); err == nil {
			t.Fatalf("accepted %q", address)
		}
	}
	if _, err := NewLoopbackPilotSSOService(nil, SSOSettings{}, "127.0.0.1:8443", nil); err == nil {
		t.Fatal("accepted an implicit CA")
	}
}
