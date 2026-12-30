package services

import (
	"context"
	"encoding/base64"
	"fmt"
	"github.com/osmansam/autotableGo/internal/testoidc"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSSOEndpointPolicy(t *testing.T) {
	policy := ssoEndpointPolicy{hosts: map[string]bool{"idp.example.test": true}}
	for _, raw := range []string{"http://idp.example.test", "https://127.0.0.1", "https://idp.example.test.evil.test", "https://user:password@idp.example.test", "https://idp.example.test:444", "https://idp.example.test/#fragment"} {
		if policy.validate(raw) == nil {
			t.Errorf("accepted unsafe endpoint %s", raw)
		}
	}
	if err := policy.validate("https://idp.example.test/oidc/token"); err != nil {
		t.Fatal(err)
	}
}

func TestSSOSealedSecretsAreBoundToPurpose(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("s", 32)))
	sealed, err := sealSSO("client-secret", key, "connection:one")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "client-secret") {
		t.Fatal("plaintext secret")
	}
	plain, err := openSSO(sealed, key, "connection:one")
	if err != nil || plain != "client-secret" {
		t.Fatalf("round trip: %q %v", plain, err)
	}
	if _, err := openSSO(sealed, key, "connection:two"); err == nil {
		t.Fatal("accepted different connection")
	}
	if _, err := openSSO(sealed, key, "flow:one"); err == nil {
		t.Fatal("accepted different purpose")
	}
}

func TestSSOTransportRejectsUnallowlistedRequestBeforeDial(t *testing.T) {
	client, cleanup := newSSOHTTPClient(ssoEndpointPolicy{hosts: map[string]bool{"idp.example.test": true}})
	defer cleanup()
	req := &http.Request{Method: "GET", URL: &url.URL{Scheme: "https", Host: "169.254.169.254", Path: "/metadata"}, Header: make(http.Header)}
	if _, err := client.Do(req.WithContext(context.Background())); err == nil {
		t.Fatal("accepted metadata request")
	}
}

func TestSSOOIDCVerification(t *testing.T) {
	fake := testoidc.New(t)
	settings := SSOSettings{CallbackURL: "https://api.example.test/api/v1/tenant/auth/sso/callback", AllowedHosts: []string{"idp.example.test"}}
	provider, err := discoverSSOOIDC(context.Background(), settings, testoidc.Issuer, "client", "secret", fake.Client)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		claims   map[string]any
		verifier string
		valid    bool
	}{
		{name: "valid", valid: true}, {name: "wrong nonce", claims: map[string]any{"nonce": "other"}}, {name: "multi audience without authorized party", claims: map[string]any{"aud": []string{"client", "other"}}},
		{name: "multi audience with authorized party", valid: true, claims: map[string]any{"aud": []string{"client", "other"}, "azp": "client"}},
		{name: "wrong authorized party", claims: map[string]any{"azp": "other"}},
		{name: "wrong audience", claims: map[string]any{"aud": "other"}}, {name: "wrong issuer", claims: map[string]any{"iss": "https://other.test"}}, {name: "expired", claims: map[string]any{"exp": time.Now().Add(-time.Minute).Unix()}}, {name: "bad signature", claims: map[string]any{"tamper": true}}, {name: "missing subject", claims: map[string]any{"sub": ""}}, {name: "wrong PKCE", verifier: strings.Repeat("x", 43)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verifier := strings.Repeat("v", 43)
			code := fake.Code(t, provider.authorizationURL("state", "nonce", verifier), tc.claims)
			if tc.verifier != "" {
				verifier = tc.verifier
			}
			subject, err := provider.verify(context.Background(), code, "nonce", verifier)
			if tc.valid {
				if err != nil || subject != "stable-subject" {
					t.Fatalf("verify %q: %v", subject, err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid proof")
			}
			if _, err := provider.verify(context.Background(), code, "nonce", verifier); err == nil {
				t.Fatal("replayed code")
			}
		})
	}
}

func TestSSOTransportIndependentOfWorkflowAllowlist(t *testing.T) {
	t.Setenv("WORKFLOW_CALL_API_ALLOWED_DOMAINS", "workflow.example.test")
	policy := ssoEndpointPolicy{hosts: map[string]bool{"idp.example.test": true}}
	var dialed string
	local, remote := net.Pipe()
	defer local.Close()
	defer remote.Close()
	transport := newSSOHTTPTransport(policy, workflowTransportResolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host != "idp.example.test" {
			t.Errorf("unexpected DNS host %s", host)
		}
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}), workflowTransportDialFunc(func(_ context.Context, _, address string) (net.Conn, error) { dialed = address; return local, nil }))
	defer transport.CloseIdleConnections()
	conn, err := transport.DialContext(context.Background(), "tcp", "idp.example.test:443")
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if dialed != "8.8.8.8:443" {
		t.Fatalf("dialed unresolved or unvalidated host %q", dialed)
	}
}

func TestSSOOIDCDiscoveryExchangeAndKeysIgnoreWorkflowAllowlist(t *testing.T) {
	t.Setenv("WORKFLOW_CALL_API_ALLOWED_DOMAINS", "workflow.example.test")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	fake := testoidc.New(t)
	policy := ssoEndpointPolicy{hosts: map[string]bool{"idp.example.test": true}}
	transport := newSSOHTTPTransport(policy, workflowTransportResolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host != "idp.example.test" {
			t.Errorf("unexpected DNS host %s", host)
		}
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}), workflowTransportDialFunc(func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "8.8.8.8:443" {
			return nil, fmt.Errorf("unvalidated dial %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, fake.Server.Listener.Addr().String())
	}))
	// Trust this fixture's certificate while retaining hostname verification.
	transport.TLSClientConfig = fake.Server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	defer transport.CloseIdleConnections()
	client := ssoHTTPClient(policy, transport)
	settings := SSOSettings{CallbackURL: "https://api.example.test/api/v1/tenant/auth/sso/callback", AllowedHosts: []string{"idp.example.test"}}
	provider, err := discoverSSOOIDC(context.Background(), settings, testoidc.Issuer, "client", "secret", client)
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("v", 43)
	code := fake.Code(t, provider.authorizationURL("state", "nonce", verifier), nil)
	subject, err := provider.verify(context.Background(), code, "nonce", verifier)
	if err != nil || subject != "stable-subject" {
		t.Fatalf("verify %q: %v", subject, err)
	}
}

func TestSSOTransportRejectsPrivateDNSAndUnallowlistedHosts(t *testing.T) {
	t.Setenv("WORKFLOW_CALL_API_ALLOWED_DOMAINS", "")
	for _, tc := range []struct {
		name, host string
		addresses  []net.IPAddr
	}{
		{"private DNS", "idp.example.test", []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}},
		{"mixed DNS", "idp.example.test", []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("127.0.0.1")}}},
		{"unallowlisted host", "elsewhere.example.test", []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}},
		{"private literal", "169.254.169.254", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := newSSOHTTPTransport(ssoEndpointPolicy{hosts: map[string]bool{"idp.example.test": true}}, workflowTransportResolverFunc(func(context.Context, string) ([]net.IPAddr, error) { return tc.addresses, nil }), workflowTransportDialFunc(func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("unsafe address reached dialer")
				return nil, nil
			}))
			defer transport.CloseIdleConnections()
			if _, err := transport.DialContext(context.Background(), "tcp", net.JoinHostPort(tc.host, "443")); err == nil {
				t.Fatal("accepted unsafe target")
			}
		})
	}
}
