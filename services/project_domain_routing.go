package services

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readconcern"
	"go.mongodb.org/mongo-driver/mongo/readpref"
)

var ErrDomainRuntimeUnauthorized = errors.New("invalid runtime domain credential")
var runtimeProjectLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

type DomainRoutingService struct {
	repo   *repositories.ProjectDomainRepository
	config models.ProjectDomainConfig
}

func NewDomainRoutingService(repo *repositories.ProjectDomainRepository, config models.ProjectDomainConfig) *DomainRoutingService {
	return &DomainRoutingService{repo: repo, config: config}
}
func (s *DomainRoutingService) allowed(p models.DomainRuntimePrincipal) bool {
	if s == nil || !s.config.Enabled || p.TenantID.IsZero() {
		return false
	}
	bound := false
	for _, c := range s.config.RuntimeCredentials {
		if c.TargetID == p.TargetID && c.TenantID == p.TenantID {
			bound = true
		}
	}
	if !bound {
		return false
	}
	for _, target := range s.config.Targets {
		if target.ID == p.TargetID {
			for _, tenant := range target.TenantIDs {
				if tenant == p.TenantID {
					return true
				}
			}
		}
	}
	return false
}
func (s *DomainRoutingService) Authenticate(token string) (models.DomainRuntimePrincipal, error) {
	if s == nil || !s.config.Enabled {
		return models.DomainRuntimePrincipal{}, ErrDomainUnavailable
	}
	candidate := sha256.Sum256([]byte(token))
	var p models.DomainRuntimePrincipal
	matched := false
	for _, c := range s.config.RuntimeCredentials {
		secret := os.Getenv(c.TokenEnv)
		digest := sha256.Sum256([]byte(secret))
		if subtle.ConstantTimeCompare(candidate[:], digest[:]) == 1 && len(secret) >= 32 && token != "" {
			p = models.DomainRuntimePrincipal{TenantID: c.TenantID, TargetID: c.TargetID}
			matched = true
		}
	}
	if !matched || !s.allowed(p) {
		return models.DomainRuntimePrincipal{}, ErrDomainRuntimeUnauthorized
	}
	return p, nil
}

// Linearizable single-document reads on the primary prevent a former primary
// or stale secondary from authorizing a revoked hostname/project. The request
// deadline bounds the majority confirmation needed during a partition.
func (s *DomainRoutingService) currentCollection(ctx context.Context, name string) *mongo.Collection {
	countDomainQuery(ctx)
	return s.repo.Database().Collection(name, options.Collection().SetReadPreference(readpref.Primary()).SetReadConcern(readconcern.Linearizable()))
}
func nativeDomainReadyFilter() bson.M {
	return bson.M{"status": "active", "operationState": bson.M{"$nin": bson.A{"quarantined", "reconciling"}}, "ownershipStatus.status": models.DomainReady, "providerOwnershipStatus.status": models.DomainReady, "dnsStatus.status": models.DomainReady, "tlsStatus.status": models.DomainReady, "routingStatus.status": models.DomainReady}
}
func (s *DomainRoutingService) authority(ctx context.Context, p models.DomainRuntimePrincipal) error {
	if s.repo == nil {
		return ErrDomainUnavailable
	}
	var row models.DomainAuthority
	if err := s.currentCollection(ctx, "project_domain_authorities").FindOne(ctx, bson.M{"_id": p.TargetID}).Decode(&row); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return ErrDomainUnavailable
		}
		return err
	}
	if row.Mode != "native" {
		return ErrDomainUnavailable
	}
	matched := false
	for _, target := range s.config.Targets {
		if target.ID == p.TargetID && row.BindingHash == models.DomainTargetBinding(target) {
			matched = true
		}
	}
	if !matched {
		return ErrDomainUnavailable
	}
	return nil
}
func (s *DomainRoutingService) ResolveDomainRouting(ctx context.Context, p models.DomainRuntimePrincipal, hostname string) (result *models.DomainRouting, resolveErr error) {
	if !s.allowed(p) {
		return nil, ErrDomainRuntimeUnauthorized
	}
	host, err := NormalizeDomainHostname(hostname, nil)
	if err != nil {
		return nil, repositories.ErrDomainNotFound
	}
	// Every trusted platform base is resolved from the current project slug.
	// These names cannot be reserved as customer claims.
	for _, target := range s.config.Targets {
		if target.ID != p.TargetID {
			continue
		}
		for _, base := range target.BaseDomains {
			if strings.HasSuffix(host, "."+base) {
				slug := strings.TrimSuffix(host, "."+base)
				if !runtimeProjectLabel.MatchString(slug) {
					return nil, repositories.ErrDomainNotFound
				}
				result, err := s.ResolveProjectDomainRouting(ctx, p, slug)
				if err != nil {
					return nil, err
				}
				result.Hostname = host
				return result, nil
			}
		}
	}
	queries := 0
	ctx = context.WithValue(ctx, domainQueryCountKey{}, &queries)
	defer func(start time.Time) { recordDomainRouting("resolve", queries, resolveErr, start) }(time.Now())
	ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	if err = s.authority(ctx, p); err != nil {
		return nil, err
	}
	f := nativeDomainReadyFilter()
	f["hostname"] = host
	f["tenantId"] = p.TenantID
	f["deploymentTargetId"] = p.TargetID
	var d models.ProjectDomain
	if err = s.currentCollection(ctx, "project_domains").FindOne(ctx, f).Decode(&d); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, repositories.ErrDomainNotFound
		}
		return nil, err
	}
	var project models.Project
	if err = s.currentCollection(ctx, "projects").FindOne(ctx, bson.M{"_id": d.ProjectID, "tenantId": p.TenantID, "isActive": true, "initializing": bson.M{"$ne": true}, "domainDeletionPending": bson.M{"$ne": true}}).Decode(&project); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, repositories.ErrDomainNotFound
		}
		return nil, err
	}
	return s.routing(ctx, p, project, host)
}
func (s *DomainRoutingService) ResolveProjectDomainRouting(ctx context.Context, p models.DomainRuntimePrincipal, slug string) (result *models.DomainRouting, resolveErr error) {
	if !s.allowed(p) {
		return nil, ErrDomainRuntimeUnauthorized
	}
	if !runtimeProjectLabel.MatchString(slug) {
		return nil, repositories.ErrDomainNotFound
	}
	queries := 0
	ctx = context.WithValue(ctx, domainQueryCountKey{}, &queries)
	defer func(start time.Time) { recordDomainRouting("project", queries, resolveErr, start) }(time.Now())
	ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	if err := s.authority(ctx, p); err != nil {
		return nil, err
	}
	filter := bson.M{"tenantId": p.TenantID, "slug": slug, "isActive": true, "initializing": bson.M{"$ne": true}, "domainDeletionPending": bson.M{"$ne": true}}
	// A platform slug is not an identity if legacy data contains competing
	// active projects. Never choose an arbitrary one for a public hostname.
	var project models.Project
	if err := s.currentCollection(ctx, "projects").FindOne(ctx, filter).Decode(&project); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, repositories.ErrDomainNotFound
		}
		return nil, err
	}
	countDomainQuery(ctx)
	n, err := s.repo.Database().Collection("projects", options.Collection().SetReadPreference(readpref.Primary())).CountDocuments(ctx, filter, options.Count().SetLimit(2))
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, ErrDomainUnavailable
	}
	return s.routing(ctx, p, project, "")
}
func (s *DomainRoutingService) routing(ctx context.Context, p models.DomainRuntimePrincipal, project models.Project, host string) (*models.DomainRouting, error) {
	var tenant models.Tenant
	if err := s.currentCollection(ctx, "tenants").FindOne(ctx, bson.M{"_id": p.TenantID, "isActive": true}).Decode(&tenant); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, repositories.ErrDomainNotFound
		}
		return nil, err
	}
	if !runtimeProjectLabel.MatchString(project.Slug) || !runtimeProjectLabel.MatchString(tenant.Slug) {
		return nil, ErrDomainUnavailable
	}
	result := &models.DomainRouting{TenantID: p.TenantID, ProjectID: project.ID, TenantSlug: tenant.Slug, ProjectSlug: project.Slug, TargetID: p.TargetID, Hostname: host, ActiveHostnames: []string{}, PlatformHostnames: []string{}, Version: project.DomainVersion}
	for _, target := range s.config.Targets {
		if target.ID == p.TargetID {
			for _, base := range target.BaseDomains {
				result.PlatformHostnames = append(result.PlatformHostnames, project.Slug+"."+base)
			}
		}
	}
	if host == "" && len(result.PlatformHostnames) > 0 {
		result.Hostname = result.PlatformHostnames[0]
	}
	f := nativeDomainReadyFilter()
	f["tenantId"] = p.TenantID
	f["projectId"] = project.ID
	f["deploymentTargetId"] = p.TargetID
	// Aliases are metadata, not an authorization cache. The exact incoming
	// claim was already checked using a primary linearizable read above.
	countDomainQuery(ctx)
	cur, err := s.repo.Database().Collection("project_domains", options.Collection().SetReadPreference(readpref.Primary())).Find(ctx, f, options.Find().SetProjection(bson.M{"_id": 1, "hostname": 1}).SetLimit(models.MaxProjectDomainAliases+1).SetBatchSize(1000))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	for {
		if cur.RemainingBatchLength() == 0 && cur.ID() != 0 {
			countDomainQuery(ctx)
		}
		if !cur.Next(ctx) {
			break
		}
		if len(result.ActiveHostnames) >= models.MaxProjectDomainAliases {
			return nil, ErrDomainUnavailable
		}
		var d models.ProjectDomain
		if err = cur.Decode(&d); err != nil {
			return nil, err
		}
		result.ActiveHostnames = append(result.ActiveHostnames, d.Hostname)
		if d.ID == project.PrimaryDomainID {
			result.PrimaryHostname = d.Hostname
		}
	}
	if err = cur.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
