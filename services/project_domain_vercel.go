package services

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/osmansam/autotableGo/models"
)

type vercelDomainProvider struct {
	client  *http.Client
	secrets DomainSecretResolver
}

func NewVercelDomainProvider(client *http.Client, secrets DomainSecretResolver) DomainProvider {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &vercelDomainProvider{client: &copyClient, secrets: secrets}
}
func (p *vercelDomainProvider) call(ctx context.Context, target models.DomainDeploymentTarget, method, path string, query url.Values, body interface{}, out interface{}) (int, error) {
	mutation := method != "GET"
	if target.ProjectID == "" || target.TokenEnv == "" || p.secrets == nil {
		return 0, &DomainProviderError{Code: "provider_not_configured", Permanent: true}
	}
	secret, err := p.secrets(target.TokenEnv)
	if err != nil || secret == "" {
		return 0, &DomainProviderError{Code: "provider_credential_unavailable", Permanent: true}
	}
	if query == nil {
		query = url.Values{}
	}
	if target.TeamID != "" {
		query.Set("teamId", target.TeamID)
	} else if target.TeamSlug != "" {
		query.Set("slug", target.TeamSlug)
	}
	var payload []byte
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return 0, &DomainProviderError{Code: "invalid_provider_request", Permanent: true}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "https://api.vercel.com"+path+"?"+query.Encode(), bytes.NewReader(payload))
	if err != nil {
		return 0, &DomainProviderError{Code: "invalid_provider_request", Permanent: true}
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, &DomainProviderError{Code: "provider_transport_unavailable", Ambiguous: mutation}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024+1))
	if err != nil || len(data) > 2*1024*1024 {
		return resp.StatusCode, &DomainProviderError{Code: "invalid_provider_response", Ambiguous: mutation}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		pe := &DomainProviderError{Code: "provider_request_rejected", Permanent: resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 429, Ambiguous: mutation && resp.StatusCode >= 500}
		if resp.StatusCode == 429 {
			pe.Code = "provider_rate_limited"
			if seconds, e := strconv.Atoi(resp.Header.Get("Retry-After")); e == nil && seconds > 0 {
				pe.RetryAfter = time.Duration(seconds) * time.Second
			} else if date, e := http.ParseTime(resp.Header.Get("Retry-After")); e == nil && date.After(time.Now()) {
				pe.RetryAfter = time.Until(date)
			}
		}
		if resp.StatusCode == 404 {
			pe.Code = "provider_not_found"
		}
		return resp.StatusCode, pe
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		return resp.StatusCode, &DomainProviderError{Code: "invalid_provider_response", Permanent: !mutation, Ambiguous: mutation}
	}
	return resp.StatusCode, nil
}

type vercelDomain struct {
	Redirect            *string                                `json:"redirect"`
	GitBranch           *string                                `json:"gitBranch"`
	CustomEnvironmentID *string                                `json:"customEnvironmentId"`
	Name                string                                 `json:"name"`
	ApexName            string                                 `json:"apexName"`
	ProjectID           string                                 `json:"projectId"`
	Verified            *bool                                  `json:"verified"`
	Verification        []struct{ Type, Domain, Value string } `json:"verification"`
}

func domainProviderObservation(ready bool, source string) models.DomainObservation {
	s := models.DomainPending
	if ready {
		s = models.DomainReady
	}
	return models.DomainObservation{Status: s, CheckedAt: time.Now().UTC(), Source: source}
}
func stateFromVercelDomain(d vercelDomain, target models.DomainDeploymentTarget, hostname string) (models.ProviderDomainState, error) {
	s := models.ProviderDomainState{DNSRecords: []models.DomainDNSRecord{}}
	if d.Name != hostname || d.ProjectID != target.ProjectID {
		s.Routing = domainProviderObservation(false, "vercel.project-domain")
		s.Routing.Status = models.DomainError
		s.Routing.ErrorCode = "provider_attachment_mismatch"
		return s, &DomainProviderError{Code: "provider_attachment_mismatch", Permanent: true}
	}
	if d.Verified == nil {
		return s, &DomainProviderError{Code: "provider_attachment_mismatch", Permanent: true}
	}
	s.Attached = true
	s.Ownership = domainProviderObservation(*d.Verified, "vercel.project-domain")
	s.Routing = domainProviderObservation(*d.Verified, "vercel.production-assignment")
	for _, override := range []*string{d.Redirect, d.GitBranch, d.CustomEnvironmentID} {
		if override != nil && strings.TrimSpace(*override) != "" {
			s.Routing.Status = models.DomainError
			s.Routing.ErrorCode = "provider_serving_assignment_mismatch"
		}
	}
	// No observation exists until its own authenticated read completes.
	s.DNS = models.DomainObservation{Status: models.DomainUnknown, Source: "vercel.domain-config"}
	s.TLS = models.DomainObservation{Status: models.DomainUnknown, Source: "vercel.certificates"}
	for _, challenge := range d.Verification {
		if challenge.Type == "TXT" && challenge.Domain != "" && challenge.Value != "" {
			s.DNSRecords = append(s.DNSRecords, models.DomainDNSRecord{Type: "TXT", Name: challenge.Domain, Value: challenge.Value})
		}
	}
	return s, nil
}
func (p *vercelDomainProvider) projectPath(t models.DomainDeploymentTarget, hostname string) string {
	return "/v9/projects/" + url.PathEscape(t.ProjectID) + "/domains/" + url.PathEscape(hostname)
}
func (p *vercelDomainProvider) validateHost(host string) error {
	normalized, err := NormalizeDomainHostname(host, nil)
	if err != nil || normalized != host {
		return &DomainProviderError{Code: "invalid_provider_hostname", Permanent: true}
	}
	return nil
}
func (p *vercelDomainProvider) Attach(ctx context.Context, t models.DomainDeploymentTarget, host string) (models.ProviderDomainState, error) {
	if err := p.validateHost(host); err != nil {
		return models.ProviderDomainState{}, err
	}
	var existing vercelDomain
	status, err := p.call(ctx, t, "GET", p.projectPath(t, host), nil, nil, &existing)
	if err == nil {
		return models.ProviderDomainState{}, &DomainProviderError{Code: "unexpected_attachment", Permanent: true}
	}
	if status != 404 {
		return models.ProviderDomainState{}, err
	}
	var added vercelDomain
	_, err = p.call(ctx, t, "POST", "/v10/projects/"+url.PathEscape(t.ProjectID)+"/domains", nil, map[string]string{"name": host}, &added)
	if err != nil {
		return models.ProviderDomainState{}, err
	}
	s, err := stateFromVercelDomain(added, t, host)
	if err != nil {
		return s, &DomainProviderError{Code: "provider_attachment_mismatch", Ambiguous: true}
	}
	return s, nil
}
func (p *vercelDomainProvider) Verify(ctx context.Context, t models.DomainDeploymentTarget, host string) (models.ProviderDomainState, error) {
	if err := p.validateHost(host); err != nil {
		return models.ProviderDomainState{}, err
	}
	var d vercelDomain
	status, err := p.call(ctx, t, "POST", p.projectPath(t, host)+"/verify", nil, struct{}{}, &d)
	if status == 400 {
		return models.ProviderDomainState{}, &DomainProviderError{Code: "provider_verification_pending", RetryAfter: time.Minute}
	}
	if err != nil {
		return models.ProviderDomainState{}, err
	}
	s, err := stateFromVercelDomain(d, t, host)
	if err != nil {
		return s, &DomainProviderError{Code: "provider_attachment_mismatch", Ambiguous: true}
	}
	return s, nil
}
func (p *vercelDomainProvider) Detach(ctx context.Context, t models.DomainDeploymentTarget, host string) error {
	if err := p.validateHost(host); err != nil {
		return err
	}
	status, err := p.call(ctx, t, "DELETE", p.projectPath(t, host), nil, nil, nil)
	if status == 404 {
		return nil
	}
	return err
}
func (p *vercelDomainProvider) Inspect(ctx context.Context, t models.DomainDeploymentTarget, host string) (models.ProviderDomainState, error) {
	if err := p.validateHost(host); err != nil {
		return models.ProviderDomainState{}, err
	}
	var d vercelDomain
	status, err := p.call(ctx, t, "GET", p.projectPath(t, host), nil, nil, &d)
	if status == 404 {
		absent := domainProviderObservation(false, "vercel.project-domain.absent")
		return models.ProviderDomainState{Ownership: absent, DNS: absent, TLS: absent, Routing: absent, DNSRecords: []models.DomainDNSRecord{}}, nil
	}
	if err != nil {
		return models.ProviderDomainState{}, err
	}
	s, err := stateFromVercelDomain(d, t, host)
	if err != nil {
		return s, err
	}
	if s.Routing.Status == models.DomainError {
		return s, &DomainProviderError{Code: s.Routing.ErrorCode, Permanent: true}
	}
	var config struct {
		Misconfigured    *bool   `json:"misconfigured"`
		ConfiguredBy     *string `json:"configuredBy"`
		RecommendedCNAME []struct {
			Rank  int
			Value string
		} `json:"recommendedCNAME"`
		RecommendedIPv4 []struct {
			Rank  int
			Value []string
		} `json:"recommendedIPv4"`
	}
	_, err = p.call(ctx, t, "GET", "/v6/domains/"+url.PathEscape(host)+"/config", url.Values{"projectIdOrName": []string{t.ProjectID}}, nil, &config)
	if err != nil {
		return s, err
	}
	if config.Misconfigured == nil {
		return s, &DomainProviderError{Code: "dns_observation_incomplete", Permanent: true}
	}
	s.DNS = domainProviderObservation(config.Misconfigured != nil && !*config.Misconfigured && config.ConfiguredBy != nil, "vercel.domain-config")
	if host == d.ApexName {
		for _, rec := range config.RecommendedIPv4 {
			if rec.Rank == 1 {
				for _, ip := range rec.Value {
					s.DNSRecords = append(s.DNSRecords, models.DomainDNSRecord{Type: "A", Name: host, Value: ip})
				}
				break
			}
		}
	} else {
		for _, rec := range config.RecommendedCNAME {
			if rec.Rank == 1 && rec.Value != "" {
				s.DNSRecords = append(s.DNSRecords, models.DomainDNSRecord{Type: "CNAME", Name: host, Value: rec.Value})
				break
			}
		}
	}
	// Eligibility for certificate issuance is intentionally not TLS readiness.
	// This bounded, provider-authenticated observation never probes user IPs.
	var certs struct {
		Certs []struct {
			CNS       []string `json:"cns"`
			CreatedAt int64    `json:"createdAt"`
			ExpiresAt int64    `json:"expiresAt"`
		} `json:"certs"`
		Pagination struct {
			Next json.RawMessage `json:"next"`
		} `json:"pagination"`
	}
	status, err = p.call(ctx, t, "GET", "/v8/certs", nil, nil, &certs)
	if err != nil {
		if status == 401 || status == 403 {
			return s, &DomainProviderError{Code: "certificate_visibility_unavailable", Permanent: true}
		}
		return s, err
	}
	now := time.Now().UnixMilli()
	for _, cert := range certs.Certs {
		if cert.ExpiresAt > now && cert.CreatedAt <= now && (&x509.Certificate{DNSNames: cert.CNS}).VerifyHostname(host) == nil {
			s.TLS = domainProviderObservation(true, "vercel.certificates")
			return s, nil
		}
	}
	// The current published endpoint does not document a cursor input. Do not
	// invent one or interpret an incomplete list as complete certificate proof.
	next := strings.Trim(string(certs.Pagination.Next), "\"")
	if next != "" && next != "null" {
		return s, &DomainProviderError{Code: "certificate_observation_incomplete", Permanent: true}
	}
	s.TLS = domainProviderObservation(false, "vercel.certificates")
	return s, nil
}
