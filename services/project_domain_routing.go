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
	if s == nil || !s.config.Enabled || (!p.AllTenants && p.TenantID.IsZero()) {
		return false
	}
	bound := false
	for _, c := range s.config.RuntimeCredentials {
		if c.TargetID == p.TargetID && c.TenantID == p.TenantID && c.AllTenants == p.AllTenants {
			bound = true
		}
	}
	if !bound {
		return false
	}
	for _, target := range s.config.Targets {
		if target.ID == p.TargetID {
			if target.AllTenants {
				return true
			}
			if p.AllTenants {
				return false
			}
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
			p = models.DomainRuntimePrincipal{TenantID: c.TenantID, TargetID: c.TargetID, AllTenants: c.AllTenants}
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
	if !p.AllTenants {
		f["tenantId"] = p.TenantID
	}
	f["deploymentTargetId"] = p.TargetID
	var d models.ProjectDomain
	if err = s.currentCollection(ctx, "project_domains").FindOne(ctx, f).Decode(&d); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, repositories.ErrDomainNotFound
		}
		return nil, err
	}
	var project models.Project
	if err = s.currentCollection(ctx, "projects").FindOne(ctx, bson.M{"_id": d.ProjectID, "tenantId": d.TenantID, "isActive": true, "initializing": bson.M{"$ne": true}, "domainDeletionPending": bson.M{"$ne": true}}).Decode(&project); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, repositories.ErrDomainNotFound
		}
		return nil, err
	}
	return s.routing(ctx, p, project, host)
}
func (s *DomainRoutingService) ResolveProjectDomainRouting(ctx context.Context, p models.DomainRuntimePrincipal, slug string, tenantSlugs ...string) (result *models.DomainRouting, resolveErr error) {
	if !s.allowed(p) {
		return nil, ErrDomainRuntimeUnauthorized
	}
	var tenantSlug string
	if len(tenantSlugs) > 1 {
		return nil, repositories.ErrDomainNotFound
	}
	if len(tenantSlugs) == 1 && tenantSlugs[0] != "" {
		tenantSlug = tenantSlugs[0]
		if !runtimeProjectLabel.MatchString(tenantSlug) || strings.Contains(tenantSlug, "--") || strings.Contains(slug, "--") {
			return nil, repositories.ErrDomainNotFound
		}
	} else if strings.Contains(slug, "--") {
		parts := strings.Split(slug, "--")
		if len(slug) > 63 {
			return nil, repositories.ErrDomainNotFound
		}
		if len(parts) == 3 && parts[0] == "t" && len(parts[1]) == 2 {
			tenantSlug, slug = parts[1], parts[2]
		} else if len(parts) == 2 && len(parts[0]) != 2 {
			tenantSlug, slug = parts[0], parts[1]
		} else {
			return nil, repositories.ErrDomainNotFound
		}
		if !runtimeProjectLabel.MatchString(tenantSlug) {
			return nil, repositories.ErrDomainNotFound
		}
	} else if p.TenantID.IsZero() {
		return nil, repositories.ErrDomainNotFound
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
	tenantID := p.TenantID
	var tenant models.Tenant
	if tenantSlug != "" {
		tenantFilter := bson.M{"slug": tenantSlug, "isActive": true}
		if !p.AllTenants {
			tenantFilter["_id"] = p.TenantID
		}
		cursor, err := s.currentCollection(ctx, "tenants").Find(ctx, tenantFilter, options.Find().SetLimit(2).SetBatchSize(2))
		if err != nil {
			return nil, err
		}
		var matches []models.Tenant
		err = cursor.All(ctx, &matches)
		_ = cursor.Close(ctx)
		if err != nil {
			return nil, err
		}
		if len(matches) == 0 {
			return nil, repositories.ErrDomainNotFound
		}
		if len(matches) != 1 {
			return nil, ErrDomainUnavailable
		}
		tenant = matches[0]
		tenantID = tenant.ID
	}
	filter := bson.M{"tenantId": tenantID, "slug": slug, "isActive": true, "initializing": bson.M{"$ne": true}, "domainDeletionPending": bson.M{"$ne": true}}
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
	if tenantSlug != "" {
		return s.routing(ctx, p, project, "", tenant)
	}
	return s.routing(ctx, p, project, "")
}
func (s *DomainRoutingService) routing(ctx context.Context, p models.DomainRuntimePrincipal, project models.Project, host string, knownTenant ...models.Tenant) (*models.DomainRouting, error) {
	var tenant models.Tenant
	if project.TenantID.IsZero() || (!p.AllTenants && project.TenantID != p.TenantID) {
		return nil, repositories.ErrDomainNotFound
	}
	if len(knownTenant) > 0 {
		tenant = knownTenant[0]
	} else if err := s.currentCollection(ctx, "tenants").FindOne(ctx, bson.M{"_id": project.TenantID, "isActive": true}).Decode(&tenant); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, repositories.ErrDomainNotFound
		}
		return nil, err
	}
	if !runtimeProjectLabel.MatchString(project.Slug) || !runtimeProjectLabel.MatchString(tenant.Slug) {
		return nil, ErrDomainUnavailable
	}
	result := &models.DomainRouting{TenantID: project.TenantID, ProjectID: project.ID, TenantSlug: tenant.Slug, ProjectSlug: project.Slug, TargetID: p.TargetID, Hostname: host, ActiveHostnames: []string{}, PlatformHostnames: []string{}, Version: project.DomainVersion}
	for _, target := range s.config.Targets {
		if target.ID == p.TargetID {
			for _, base := range target.BaseDomains {
				label := project.Slug
				validAlias := true
				if target.AllTenants {
					var labelErr error
					label, labelErr = platformWebsiteLabel(tenant.Slug, project.Slug)
					validAlias = labelErr == nil
				}
				if validAlias {
					result.PlatformHostnames = append(result.PlatformHostnames, label+"."+base)
				}
				if target.AllTenants && !p.TenantID.IsZero() && p.TenantID == project.TenantID {
					result.PlatformHostnames = append(result.PlatformHostnames, project.Slug+"."+base)
				}
			}
		}
	}
	f := nativeDomainReadyFilter()
	f["tenantId"] = project.TenantID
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
	if result.Hostname == "" {
		switch {
		case len(result.PlatformHostnames) > 0:
			result.Hostname = result.PlatformHostnames[0]
		case result.PrimaryHostname != "":
			result.Hostname = result.PrimaryHostname
		case len(result.ActiveHostnames) > 0:
			result.Hostname = result.ActiveHostnames[0]
		default:
			return nil, repositories.ErrDomainNotFound
		}
	}
	return result, nil
}
