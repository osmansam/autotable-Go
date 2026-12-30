//go:build integration

package services

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"go.mongodb.org/mongo-driver/mongo"
	"net"
	"net/http"
)

type pilotResolver struct{}

func (pilotResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return []net.IPAddr{{IP: net.ParseIP("198.51.100.10")}}, nil
}

type pilotDialer struct{ address string }

func (d pilotDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if address != "198.51.100.10:443" {
		return nil, fmt.Errorf("pilot rejects unexpected dial target")
	}
	return (&net.Dialer{}).DialContext(ctx, network, d.address)
}

// NewLoopbackPilotSSOService exists only in integration builds. TLS hostname,
// endpoint allowlist and OIDC proof checks remain enabled; only task-owned
// loopback routing and its private CA are supplied explicitly by the fixture.
func NewLoopbackPilotSSOService(db *mongo.Database, settings SSOSettings, address string, roots *x509.CertPool) (*ManagementSSOService, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || roots == nil {
		return nil, fmt.Errorf("pilot requires a loopback target and explicit CA")
	}
	service := NewManagementSSOService(db, settings)
	service.httpClientFactory = func(policy ssoEndpointPolicy) (*http.Client, func()) {
		transport := newSSOHTTPTransport(policy, pilotResolver{}, pilotDialer{address})
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		return ssoHTTPClient(policy, transport), transport.CloseIdleConnections
	}
	return service, nil
}
