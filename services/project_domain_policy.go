package services

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/netip"
	"strings"
	"time"
	"unicode"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/net/idna"
)

func NormalizeDomainHostname(raw string, reservedBases []string) (string, error) {
	host := strings.TrimSpace(raw)
	bad := func() (string, error) {
		return "", errors.New("enter a valid custom hostname without URL, path, port or wildcard")
	}
	if host == "" || strings.ContainsAny(host, "/\\:@?#%*[]") || strings.IndexFunc(host, unicode.IsSpace) >= 0 {
		return bad()
	}
	host = strings.TrimSuffix(host, ".")
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return bad()
	}
	host = strings.ToLower(ascii)
	if len(host) > 253 || !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") {
		return bad()
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return bad()
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return bad()
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') && c != '-' {
				return bad()
			}
		}
	}
	for _, base := range reservedBases {
		base = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(base), "."))
		if base != "" && (host == base || strings.HasSuffix(host, "."+base)) {
			return bad()
		}
	}
	return host, nil
}

func NewDomainChallenge(scope models.DomainScope, domainID primitive.ObjectID, version int64) (models.DomainDNSRecord, error) {
	if scope.TenantID.IsZero() || scope.ProjectID.IsZero() || domainID.IsZero() || version < 1 {
		return models.DomainDNSRecord{}, errors.New("domain challenge requires a valid scoped generation")
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return models.DomainDNSRecord{}, err
	}
	// The record's hostname and stable scope/generation are persisted together by
	// reservation. Its nonce is intended to be public DNS proof, not a bearer key.
	return models.DomainDNSRecord{Type: "TXT", Value: "autotable-domain-verification=" + base64.RawURLEncoding.EncodeToString(nonce[:])}, nil
}

func NextInitialDomainCheck(createdAt, now time.Time, count int, policy models.DomainPolicy) (time.Time, bool) {
	if count < 0 || count >= policy.MaxAutoChecks || !now.Before(createdAt.Add(policy.AutoCheckWindow)) {
		return time.Time{}, false
	}
	delay := policy.InitialCheckInterval
	if delay <= 0 || policy.MaxCheckInterval <= 0 {
		return time.Time{}, false
	}
	for i := 0; i < count && delay < policy.MaxCheckInterval; i++ {
		if delay > policy.MaxCheckInterval/2 {
			delay = policy.MaxCheckInterval
			break
		}
		delay *= 2
	}
	if delay > policy.MaxCheckInterval {
		delay = policy.MaxCheckInterval
	}
	next := now.Add(delay)
	if !next.Before(createdAt.Add(policy.AutoCheckWindow)) {
		return time.Time{}, false
	}
	return next, true
}

type DomainAllowanceProvider interface {
	Allowance(context.Context, models.DomainScope) (models.DomainAllowance, error)
}
type ConfiguredDomainAllowance struct{ Policy models.DomainPolicy }

func (p ConfiguredDomainAllowance) Allowance(_ context.Context, _ models.DomainScope) (models.DomainAllowance, error) {
	if p.Policy.MaxDomainsProject <= 0 || p.Policy.MaxDomainsTenant <= 0 {
		return models.DomainAllowance{}, errors.New("domain allowance is not configured")
	}
	return models.DomainAllowance{ProjectLimit: p.Policy.MaxDomainsProject, TenantLimit: p.Policy.MaxDomainsTenant}, nil
}
