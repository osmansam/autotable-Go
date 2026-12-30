// Package testoidc supplies a disposable local OIDC provider for authentication
// interoperability tests. It is never installed in application routes.
package testoidc

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const Issuer = "https://idp.example.test"

type grant struct {
	nonce, challenge string
	claims           map[string]any
}
type Provider struct {
	mu     sync.Mutex
	grants map[string]grant
	key    *rsa.PrivateKey
	Client *http.Client
	Server *httptest.Server
}
type redirectTransport struct {
	base    http.RoundTripper
	address *url.URL
}

func (t redirectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "idp.example.test" {
		return nil, fmt.Errorf("unexpected provider request")
	}
	copy := r.Clone(r.Context())
	u := *r.URL
	u.Scheme = t.address.Scheme
	u.Host = t.address.Host
	copy.URL = &u
	return t.base.RoundTrip(copy)
}
func New(t *testing.T) *Provider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{key: key, grants: make(map[string]grant)}
	certificate := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"idp.example.test"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	p.Server = httptest.NewUnstartedServer(http.HandlerFunc(p.serve))
	p.Server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	p.Server.StartTLS()
	t.Cleanup(p.Server.Close)
	target, _ := url.Parse(p.Server.URL)
	p.Client = &http.Client{Transport: redirectTransport{p.Server.Client().Transport, target}, Timeout: 5 * time.Second}
	return p
}
func (p *Provider) Code(t *testing.T, authURL string, overrides map[string]any) string {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme != "https" || u.Host != "idp.example.test" || q.Get("response_type") != "code" || q.Get("scope") != "openid" || q.Get("client_id") != "client" || q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("state") == "" || q.Get("prompt") != "login" {
		t.Fatalf("invalid authorization request: %s", authURL)
	}
	code := fmt.Sprintf("code-%d", time.Now().UnixNano())
	p.mu.Lock()
	p.grants[code] = grant{q.Get("nonce"), q.Get("code_challenge"), overrides}
	p.mu.Unlock()
	return code
}
func (p *Provider) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": Issuer, "authorization_endpoint": Issuer + "/authorize", "token_endpoint": Issuer + "/token", "jwks_uri": Issuer + "/keys", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"}, "code_challenge_methods_supported": []string{"S256"}})
	case "/keys":
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "test-key", "use": "sig", "alg": "RS256", "n": base64.RawURLEncoding.EncodeToString(p.key.PublicKey.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(p.key.PublicKey.E)).Bytes())}}})
	case "/token":
		_ = r.ParseForm()
		client, secret, _ := r.BasicAuth()
		if client == "" {
			client = r.Form.Get("client_id")
			secret = r.Form.Get("client_secret")
		}
		if client != "client" || secret != "secret" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		p.mu.Lock()
		g, ok := p.grants[r.Form.Get("code")]
		delete(p.grants, r.Form.Get("code"))
		p.mu.Unlock()
		h := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(h[:]) != g.challenge || r.Form.Get("grant_type") != "authorization_code" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		claims := jwt.MapClaims{"iss": Issuer, "sub": "stable-subject", "aud": "client", "exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix(), "nonce": g.nonce}
		for k, v := range g.claims {
			claims[k] = v
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		token.Header["kid"] = "test-key"
		signed, _ := token.SignedString(p.key)
		if v, ok := g.claims["tamper"].(bool); ok && v {
			parts := strings.Split(signed, ".")
			parts[2] = base64.RawURLEncoding.EncodeToString(make([]byte, 256))
			signed = strings.Join(parts, ".")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "test-access-token", "token_type": "Bearer", "expires_in": 60, "id_token": signed})
	default:
		w.WriteHeader(404)
	}
}
