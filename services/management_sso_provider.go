package services

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

var ErrSSOInvalid = errors.New("SSO request expired or invalid")
var ErrSSOUnavailable = errors.New("SSO is not configured or unavailable")
var ErrSSONotLinked = errors.New("SSO identity is not linked to an active tenant account")

type SSOSettings struct {
	EncryptionKey string
	CallbackURL   string
	PanelURL      string // exact completion URL, never a request parameter
	AllowedHosts  []string
}

func (s SSOSettings) Validate() error {
	if _, err := ssoCipher(s.EncryptionKey); err != nil {
		return ErrSSOUnavailable
	}
	for _, raw := range []string{s.CallbackURL, s.PanelURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
			return ErrSSOUnavailable
		}
	}
	callback, _ := url.Parse(s.CallbackURL)
	panel, _ := url.Parse(s.PanelURL)
	if callback.Path != "/api/v1/tenant/auth/sso/callback" || panel.Path != "/auth/sso/callback" {
		return ErrSSOUnavailable
	}
	if len(s.AllowedHosts) == 0 {
		return ErrSSOUnavailable
	}
	for _, host := range s.AllowedHosts {
		if host == "" || host != strings.ToLower(strings.TrimSpace(host)) || strings.ContainsAny(host, "/:@* ") || net.ParseIP(host) != nil || strings.Contains(host, "localhost") {
			return ErrSSOUnavailable
		}
	}
	return nil
}

type ssoEndpointPolicy struct{ hosts map[string]bool }

func (p ssoEndpointPolicy) validate(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Hostname() == "" || (u.Port() != "" && u.Port() != "443") || !p.hosts[strings.ToLower(u.Hostname())] || net.ParseIP(u.Hostname()) != nil {
		return ErrSSOUnavailable
	}
	return nil
}

type ssoRoundTripper struct {
	policy ssoEndpointPolicy
	next   http.RoundTripper
}

func (s ssoRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := s.policy.validate(r.URL.String()); err != nil {
		return nil, err
	}
	response, err := s.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	// Discovery/JWKS/token responses are small. Bound memory even for a trusted host.
	response.Body = &ssoLimitedBody{Reader: io.LimitReader(response.Body, 1<<20), Closer: response.Body}
	return response, nil
}

type ssoLimitedBody struct {
	io.Reader
	io.Closer
}

func newSSOHTTPClient(p ssoEndpointPolicy) (*http.Client, func()) {
	transport := newSSOHTTPTransport(p, nil, nil)
	return ssoHTTPClient(p, transport), transport.CloseIdleConnections
}

func ssoCipher(key string) (cipher.AEAD, error) {
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decoded) != 32 {
		return nil, ErrSSOUnavailable
	}
	block, err := aes.NewCipher(decoded)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
func sealSSO(plain, key, purpose string) (string, error) {
	aead, err := ssoCipher(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(plain), []byte("autotable-sso-v1:"+purpose))), nil
}
func openSSO(sealed, key, purpose string) (string, error) {
	aead, err := ssoCipher(key)
	if err != nil {
		return "", err
	}
	data, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(data) < aead.NonceSize()+aead.Overhead() {
		return "", ErrSSOInvalid
	}
	plain, err := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], []byte("autotable-sso-v1:"+purpose))
	if err != nil {
		return "", ErrSSOInvalid
	}
	return string(plain), nil
}
func ssoRandom() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
func ssoHash(value string) string {
	v := sha256.Sum256([]byte("autotable-sso-v1:" + value))
	return hex.EncodeToString(v[:])
}

type ssoOIDC struct {
	provider *oidc.Provider
	oauth    oauth2.Config
	client   *http.Client
}

func discoverSSOOIDC(ctx context.Context, settings SSOSettings, issuer, clientID, secret string, client *http.Client) (*ssoOIDC, error) {
	hosts := make(map[string]bool)
	for _, host := range settings.AllowedHosts {
		hosts[host] = true
	}
	policy := ssoEndpointPolicy{hosts}
	if err := policy.validate(issuer); err != nil {
		return nil, err
	}
	u, _ := url.Parse(issuer)
	if u.RawQuery != "" {
		return nil, ErrSSOInvalid
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), issuer)
	if err != nil {
		return nil, fmt.Errorf("%w: provider discovery failed", ErrSSOUnavailable)
	}
	var metadata struct {
		JWKS string   `json:"jwks_uri"`
		PKCE []string `json:"code_challenge_methods_supported"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, ErrSSOUnavailable
	}
	ep := provider.Endpoint()
	for _, endpoint := range []string{ep.AuthURL, ep.TokenURL, metadata.JWKS} {
		if policy.validate(endpoint) != nil {
			return nil, ErrSSOUnavailable
		}
	}
	// Require explicit S256 support for this pilot; never downgrade PKCE.
	supported := false
	for _, method := range metadata.PKCE {
		if method == "S256" {
			supported = true
		}
	}
	if !supported {
		return nil, ErrSSOUnavailable
	}
	return &ssoOIDC{provider: provider, client: client, oauth: oauth2.Config{ClientID: clientID, ClientSecret: secret, RedirectURL: settings.CallbackURL, Endpoint: ep, Scopes: []string{oidc.ScopeOpenID}}}, nil
}
func (p *ssoOIDC) authorizationURL(state, nonce, verifier string) string {
	return p.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("prompt", "login"))
}
func (p *ssoOIDC) verify(ctx context.Context, code, nonce, verifier string) (string, error) {
	if code == "" || len(code) > 8192 {
		return "", ErrSSOInvalid
	}
	ctx = oidc.ClientContext(ctx, p.client)
	token, err := p.oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return "", ErrSSOInvalid
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return "", ErrSSOInvalid
	}
	verified, err := p.provider.Verifier(&oidc.Config{ClientID: p.oauth.ClientID, SupportedSigningAlgs: []string{oidc.RS256, oidc.ES256}}).Verify(ctx, raw)
	if err != nil || verified.Nonce != nonce || nonce == "" || verified.Subject == "" || len(verified.Subject) > 512 {
		return "", ErrSSOInvalid
	}
	var authorizedParty struct {
		AZP string `json:"azp"`
	}
	if verified.Claims(&authorizedParty) != nil || (len(verified.Audience) > 1 && authorizedParty.AZP != p.oauth.ClientID) || (authorizedParty.AZP != "" && authorizedParty.AZP != p.oauth.ClientID) {
		return "", ErrSSOInvalid
	}
	if access := token.AccessToken; verified.AccessTokenHash != "" && (access == "" || verified.VerifyAccessToken(access) != nil) {
		return "", ErrSSOInvalid
	}
	return verified.Subject, nil
}

func newSSOHTTPTransport(p ssoEndpointPolicy, resolver workflowIPResolver, dialer workflowNetworkDialer) *http.Transport {
	return newPinnedPublicHTTPTransport(resolver, dialer, func(host string) bool {
		return p.validate("https://"+net.JoinHostPort(host, "443")) == nil
	})
}

func ssoHTTPClient(policy ssoEndpointPolicy, transport http.RoundTripper) *http.Client {
	return &http.Client{Transport: ssoRoundTripper{policy, transport}, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
