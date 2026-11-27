package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/models"
)

type domainRoundTrip func(*http.Request) (*http.Response, error)

func (f domainRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func domainHTTP(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}
func domainTestTarget() models.DomainDeploymentTarget {
	return models.DomainDeploymentTarget{ID: "shared", Provider: "vercel", ProjectID: "prj_test", TeamID: "team_test", TokenEnv: "TEST_PROVIDER_TOKEN"}
}
func domainProviderFixture(t *testing.T, certs string) DomainProvider {
	t.Helper()
	return NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v8/certs" && r.URL.Query().Has("until") {
			t.Error("sent an undocumented certificate pagination parameter")
		}
		if r.URL.Host != "api.vercel.com" || r.Header.Get("Authorization") != "Bearer private-test-key" || r.URL.Query().Get("teamId") != "team_test" {
			t.Errorf("unsafe provider request: host=%q scoped=%q", r.URL.Host, r.URL.Query().Get("teamId"))
		}
		switch r.URL.Path {
		case "/v9/projects/prj_test/domains/example.com":
			return domainHTTP(200, `{"name":"example.com","projectId":"prj_test","apexName":"example.com","verified":true}`), nil
		case "/v6/domains/example.com/config":
			return domainHTTP(200, `{"configuredBy":"A","misconfigured":false,"acceptedChallenges":["http-01"],"recommendedIPv4":[{"rank":2,"value":["203.0.113.2"]},{"rank":1,"value":["203.0.113.10"]}],"recommendedCNAME":[{"rank":1,"value":"assigned.vercel-dns.example"}]}`), nil
		case "/v8/certs":
			return domainHTTP(200, certs), nil
		default:
			t.Errorf("unexpected provider operation %s %s", r.Method, r.URL.Path)
			return domainHTTP(404, `{}`), nil
		}
	})}, func(string) (string, error) { return "private-test-key", nil })
}

func TestDomainVercelDNSIsNotCertificateReadiness(t *testing.T) {
	p := domainProviderFixture(t, `{"certs":[],"pagination":{"next":null}}`)
	s, err := p.Inspect(context.Background(), domainTestTarget(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Attached || s.Ownership.Status != models.DomainReady || s.DNS.Status != models.DomainReady || s.TLS.Status == models.DomainReady {
		t.Fatalf("DNS eligibility activated TLS: %+v", s)
	}
	if len(s.DNSRecords) != 1 || s.DNSRecords[0].Value != "203.0.113.10" {
		t.Fatalf("provider-recommended DNS not used: %+v", s.DNSRecords)
	}
}
func TestDomainVercelValidCertificateReadiness(t *testing.T) {
	p := domainProviderFixture(t, fmt.Sprintf(`{"certs":[{"id":"cert_one","cns":["example.com"],"createdAt":%d,"expiresAt":%d,"autoRenew":true}],"pagination":{"next":null}}`, time.Now().Add(-time.Hour).UnixMilli(), time.Now().Add(time.Hour).UnixMilli()))
	s, err := p.Inspect(context.Background(), domainTestTarget(), "example.com")
	if err != nil || s.TLS.Status != models.DomainReady {
		t.Fatalf("valid provider certificate not observed: %+v %v", s, err)
	}
}
func TestDomainVercelUnexpectedAttachmentNotAdopted(t *testing.T) {
	p := domainProviderFixture(t, `{"certs":[]}`)
	_, err := p.Attach(context.Background(), domainTestTarget(), "example.com")
	var providerErr *DomainProviderError
	if !errors.As(err, &providerErr) || providerErr.Code != "unexpected_attachment" {
		t.Fatalf("silently adopted existing provider attachment: %v", err)
	}
}
func TestDomainVercelMutationTimeoutIsAmbiguous(t *testing.T) {
	p := NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(r *http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })}, func(string) (string, error) { return "private-test-key", nil })
	err := p.Detach(context.Background(), domainTestTarget(), "example.com")
	var providerErr *DomainProviderError
	if !errors.As(err, &providerErr) || !providerErr.Ambiguous || strings.Contains(err.Error(), "private-test-key") {
		t.Fatalf("mutation uncertainty not retained/sanitized: %v", err)
	}
	_, err = p.Inspect(context.Background(), domainTestTarget(), "example.com")
	if !errors.As(err, &providerErr) || providerErr.Ambiguous {
		t.Fatalf("read-only timeout treated as mutation: %v", err)
	}
}
func TestDomainVercelRetryAfterAndCertificatePermission(t *testing.T) {
	for _, status := range []int{429, 403} {
		p := NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(r.URL.Path, "/v9/") {
				return domainHTTP(200, `{"name":"example.com","projectId":"prj_test","apexName":"example.com","verified":true}`), nil
			}
			if strings.HasPrefix(r.URL.Path, "/v6/") {
				return domainHTTP(200, `{"configuredBy":"A","misconfigured":false}`), nil
			}
			resp := domainHTTP(status, `{"error":{"message":"private-test-key must never be returned"}}`)
			resp.Header.Set("Retry-After", "120")
			return resp, nil
		})}, func(string) (string, error) { return "private-test-key", nil })
		_, err := p.Inspect(context.Background(), domainTestTarget(), "example.com")
		var pe *DomainProviderError
		if !errors.As(err, &pe) || strings.Contains(err.Error(), "private-test-key") {
			t.Fatalf("unsafe error: %v", err)
		}
		if status == 429 && (pe.RetryAfter != 2*time.Minute || pe.Permanent) {
			t.Fatalf("rate limit retry not preserved: %+v", pe)
		}
		if status == 403 && pe.Code != "certificate_visibility_unavailable" {
			t.Fatalf("missing cert capability not explicit: %+v", pe)
		}
	}
}
func TestDomainVercelWrongTargetAndUnsafeHostRejected(t *testing.T) {
	p := NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(r *http.Request) (*http.Response, error) {
		return domainHTTP(200, `{"name":"example.com","projectId":"prj_other","verified":true}`), nil
	})}, func(string) (string, error) { return "key", nil })
	if _, err := p.Inspect(context.Background(), domainTestTarget(), "example.com"); err == nil {
		t.Fatal("wrong project attachment accepted")
	}
	if _, err := p.Inspect(context.Background(), domainTestTarget(), "evil.example/path"); err == nil {
		t.Fatal("unsafe path accepted as hostname")
	}
}

func TestDomainVercelIncompleteCertificateObservationFailsClosed(t *testing.T) {
	p := domainProviderFixture(t, `{"certs":[],"pagination":{"next":12345}}`)
	state, err := p.Inspect(context.Background(), domainTestTarget(), "example.com")
	var pe *DomainProviderError
	if !errors.As(err, &pe) || pe.Code != "certificate_observation_incomplete" || state.TLS.Status == models.DomainReady {
		t.Fatalf("incomplete evidence was treated as complete: %+v %v", state, err)
	}
}

func TestDomainVercelSubdomainUsesPreferredCNAME(t *testing.T) {
	p := NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v9/"):
			return domainHTTP(200, `{"name":"www.example.com","apexName":"example.com","projectId":"prj_test","verified":true}`), nil
		case strings.HasPrefix(r.URL.Path, "/v6/"):
			return domainHTTP(200, `{"configuredBy":"CNAME","misconfigured":false,"recommendedCNAME":[{"rank":2,"value":"old.example"},{"rank":1,"value":"preferred.example"}]}`), nil
		default:
			return domainHTTP(200, `{"certs":[]}`), nil
		}
	})}, func(string) (string, error) { return "key", nil })
	state, err := p.Inspect(context.Background(), domainTestTarget(), "www.example.com")
	if err != nil || len(state.DNSRecords) != 1 || state.DNSRecords[0].Type != "CNAME" || state.DNSRecords[0].Value != "preferred.example" {
		t.Fatalf("wrong DNS recommendation: %+v %v", state, err)
	}
}

func TestDomainVercelPendingVerificationKeepsAutomaticChecks(t *testing.T) {
	p := NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(r *http.Request) (*http.Response, error) {
		return domainHTTP(400, `{"error":{"code":"verification_failed","message":"TXT not propagated"}}`), nil
	})}, func(string) (string, error) { return "key", nil })
	_, err := p.Verify(context.Background(), domainTestTarget(), "example.com")
	var pe *DomainProviderError
	if !errors.As(err, &pe) || pe.Permanent || pe.Ambiguous || pe.Code != "provider_verification_pending" {
		t.Fatalf("pending provider verification stopped automatic checks: %v", err)
	}
}

func TestDomainVercelRoutingRequiresProductionServingAssignment(t *testing.T) {
	for _, field := range []string{"redirect", "gitBranch", "customEnvironmentId"} {
		t.Run(field, func(t *testing.T) {
			provider := NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/v9/"):
					return domainHTTP(200, fmt.Sprintf(`{"name":"example.com","apexName":"example.com","projectId":"prj_test","verified":true,%q:"other-destination"}`, field)), nil
				case strings.HasPrefix(r.URL.Path, "/v6/"):
					return domainHTTP(200, `{"misconfigured":false,"configuredBy":"A"}`), nil
				default:
					return domainHTTP(200, fmt.Sprintf(`{"certs":[{"cns":["example.com"],"createdAt":%d,"expiresAt":%d}]}`, time.Now().Add(-time.Hour).UnixMilli(), time.Now().Add(time.Hour).UnixMilli())), nil
				}
			})}, func(string) (string, error) { return "fixture-key", nil })
			state, err := provider.Inspect(context.Background(), domainTestTarget(), "example.com")
			if state.Ownership.Status != models.DomainReady || state.Routing.Status == models.DomainReady || state.Routing.ErrorCode == "" {
				t.Fatalf("verified %s was incorrectly production ready: %+v %v", field, state, err)
			}
		})
	}
}
func TestDomainVercelConfirmedAbsenceHasFreshNegativeObservations(t *testing.T) {
	provider := NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(*http.Request) (*http.Response, error) { return domainHTTP(404, `{}`), nil })}, func(string) (string, error) { return "fixture-key", nil })
	state, err := provider.Inspect(context.Background(), domainTestTarget(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, observation := range []models.DomainObservation{state.Ownership, state.DNS, state.TLS, state.Routing} {
		if observation.Status != models.DomainPending || observation.CheckedAt.IsZero() {
			t.Fatalf("confirmed absence left old observations usable: %+v", state)
		}
	}
}
func TestDomainVercelUnavailableCertificateIsNotNegativeTLSEvidence(t *testing.T) {
	provider := NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v9/"):
			return domainHTTP(200, `{"name":"example.com","projectId":"prj_test","verified":true}`), nil
		case strings.HasPrefix(r.URL.Path, "/v6/"):
			return domainHTTP(200, `{"misconfigured":true,"configuredBy":"A"}`), nil
		default:
			return domainHTTP(503, `{}`), nil
		}
	})}, func(string) (string, error) { return "fixture-key", nil })
	state, err := provider.Inspect(context.Background(), domainTestTarget(), "example.com")
	if err == nil || state.DNS.Status != models.DomainPending || state.DNS.CheckedAt.IsZero() || state.TLS.Status != models.DomainUnknown || !state.TLS.CheckedAt.IsZero() {
		t.Fatalf("unobserved TLS looked like a completed negative observation: %+v %v", state, err)
	}
}

func TestDomainVercelWrongProjectObservationIsDefiniteRoutingFailure(t *testing.T) {
	p := NewVercelDomainProvider(&http.Client{Transport: domainRoundTrip(func(*http.Request) (*http.Response, error) {
		return domainHTTP(200, `{"name":"example.com","projectId":"prj_other","verified":true}`), nil
	})}, func(string) (string, error) { return "fixture-key", nil })
	state, err := p.Inspect(context.Background(), domainTestTarget(), "example.com")
	if err == nil || state.Routing.Status != models.DomainError || state.Routing.CheckedAt.IsZero() {
		t.Fatalf("known wrong project became unavailable evidence only: %+v %v", state, err)
	}
}
