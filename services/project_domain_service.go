package services

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var ErrDomainInvalid = errors.New("invalid domain request")
var ErrDomainUnavailable = errors.New("native domain management is unavailable")

type ProjectDomainService struct {
	repo       *repositories.ProjectDomainRepository
	authorizer ManagementAuthorizer
	allowances DomainAllowanceProvider
	config     models.ProjectDomainConfig
}

func NewProjectDomainService(repo *repositories.ProjectDomainRepository, authorizer ManagementAuthorizer, allowances DomainAllowanceProvider, config models.ProjectDomainConfig) *ProjectDomainService {
	if allowances == nil {
		allowances = ConfiguredDomainAllowance{Policy: config.Policy}
	}
	return &ProjectDomainService{repo: repo, authorizer: authorizer, allowances: allowances, config: config}
}
func (s *ProjectDomainService) allowance(ctx context.Context, scope models.DomainScope) (models.DomainAllowance, error) {
	allowance, err := s.allowances.Allowance(ctx, scope)
	if allowance.ProjectLimit > models.MaxProjectDomainAliases {
		allowance.ProjectLimit = models.MaxProjectDomainAliases
	}
	return allowance, err
}
func (s *ProjectDomainService) Enabled() bool { return s != nil && s.config.Enabled }
func (s *ProjectDomainService) authorize(ctx context.Context, actor models.ManagementAuthorizationSubject, target models.ManagementAuthorizationTarget, permission ManagementPermission) (models.DomainScope, error) {
	if !s.Enabled() {
		return models.DomainScope{}, ErrDomainUnavailable
	}
	if s.authorizer == nil {
		return models.DomainScope{}, ErrManagementForbidden
	}
	if err := s.authorizer.Authorize(ctx, actor, target, permission); err != nil {
		return models.DomainScope{}, err
	}
	tenant, e1 := primitive.ObjectIDFromHex(target.TenantID)
	project, e2 := primitive.ObjectIDFromHex(target.ProjectID)
	if e1 != nil || e2 != nil || actor.TenantID != target.TenantID {
		return models.DomainScope{}, ErrDomainInvalid
	}
	return models.DomainScope{TenantID: tenant, ProjectID: project}, nil
}
func (s *ProjectDomainService) targetFor(scope models.DomainScope) (models.DomainDeploymentTarget, error) {
	var found *models.DomainDeploymentTarget
	for i := range s.config.Targets {
		if s.config.Targets[i].AllTenants {
			if found != nil {
				return models.DomainDeploymentTarget{}, ErrDomainUnavailable
			}
			found = &s.config.Targets[i]
			continue
		}
		for _, tenant := range s.config.Targets[i].TenantIDs {
			if tenant == scope.TenantID {
				if found != nil {
					return models.DomainDeploymentTarget{}, ErrDomainUnavailable
				}
				found = &s.config.Targets[i]
			}
		}
	}
	if found == nil {
		return models.DomainDeploymentTarget{}, ErrDomainUnavailable
	}
	return *found, nil
}
func (s *ProjectDomainService) requireNativeAuthority(ctx context.Context, target models.DomainDeploymentTarget) error {
	if s.repo == nil {
		return ErrDomainUnavailable
	}
	if err := s.repo.CheckDomainTarget(ctx, target, "native"); err != nil {
		return ErrDomainUnavailable
	}
	return nil
}
func (s *ProjectDomainService) Add(ctx context.Context, actor models.ManagementAuthorizationSubject, target models.ManagementAuthorizationTarget, hostname string) (*models.ProjectDomain, error) {
	scope, err := s.authorize(ctx, actor, target, PermissionProjectDomainsManage)
	if err != nil {
		return nil, err
	}
	if s.config.WritePolicyInvalid {
		return nil, ErrDomainUnavailable
	}
	var reserved []string
	for _, t := range s.config.Targets {
		reserved = append(reserved, t.BaseDomains...)
	}
	host, err := NormalizeDomainHostname(hostname, reserved)
	if err != nil {
		return nil, ErrDomainInvalid
	}
	deployment, err := s.targetFor(scope)
	if err != nil {
		return nil, err
	}
	if deployment.TokenEnv != "" && os.Getenv(deployment.TokenEnv) == "" {
		return nil, ErrDomainUnavailable
	}
	if err = s.requireNativeAuthority(ctx, deployment); err != nil {
		return nil, err
	}
	actorID, err := primitive.ObjectIDFromHex(actor.UserID)
	if err != nil {
		return nil, ErrDomainInvalid
	}
	challenge, err := NewDomainChallenge(scope, primitive.NewObjectID(), 1)
	if err != nil {
		return nil, err
	}
	allowance, err := s.allowance(ctx, scope)
	if err != nil {
		return nil, err
	}
	return s.repo.Reserve(ctx, models.DomainReservationInput{Scope: scope, Hostname: host, ActorID: actorID, TargetID: deployment.ID, TargetBinding: models.DomainTargetBinding(deployment), Now: time.Now().UTC(), Policy: s.config.Policy, Allowance: allowance, Challenge: challenge})
}
func (s *ProjectDomainService) List(ctx context.Context, actor models.ManagementAuthorizationSubject, target models.ManagementAuthorizationTarget, page, limit int) (models.DomainPage, error) {
	scope, err := s.authorize(ctx, actor, target, PermissionProjectDomainsRead)
	if err != nil {
		return models.DomainPage{}, err
	}
	if page < 1 || page > 100000 || limit < 1 || limit > 100 {
		return models.DomainPage{}, ErrDomainInvalid
	}
	if s.repo == nil {
		return models.DomainPage{}, ErrDomainUnavailable
	}
	result, err := s.repo.List(ctx, scope, page, limit)
	if err != nil {
		return result, err
	}
	result.Allowance, err = s.allowance(ctx, scope)
	if err != nil {
		return result, err
	}
	deployment, e := s.targetFor(scope)
	if e == nil && len(deployment.BaseDomains) > 0 {
		var project models.Project
		if err = s.repo.Database().Collection("projects").FindOne(ctx, bson.M{"_id": scope.ProjectID, "tenantId": scope.TenantID}).Decode(&project); err != nil {
			return result, err
		}
		label := project.Slug
		if deployment.AllTenants {
			var tenant models.Tenant
			if err = s.repo.Database().Collection("tenants").FindOne(ctx, bson.M{"_id": scope.TenantID, "isActive": true}).Decode(&tenant); err != nil {
				return result, err
			}
			var labelErr error
			label, labelErr = platformWebsiteLabel(tenant.Slug, project.Slug)
			if labelErr != nil {
				return result, nil
			}
		}
		result.PlatformHostname = label + "." + deployment.BaseDomains[0]
	}
	return result, nil
}
func (s *ProjectDomainService) mutate(ctx context.Context, actor models.ManagementAuthorizationSubject, target models.ManagementAuthorizationTarget, id, kind string) (*models.ProjectDomain, error) {
	scope, err := s.authorize(ctx, actor, target, PermissionProjectDomainsManage)
	if err != nil {
		return nil, err
	}
	if s.config.WritePolicyInvalid && kind != "remove" {
		return nil, ErrDomainUnavailable
	}
	domainID, err := primitive.ObjectIDFromHex(id)
	if err != nil {
		return nil, ErrDomainInvalid
	}
	deployment, err := s.targetFor(scope)
	if err != nil {
		return nil, err
	}
	if kind == "verify" && deployment.TokenEnv != "" && os.Getenv(deployment.TokenEnv) == "" {
		return nil, ErrDomainUnavailable
	}
	if err = s.requireNativeAuthority(ctx, deployment); err != nil {
		return nil, err
	}
	actorID, err := primitive.ObjectIDFromHex(actor.UserID)
	if err != nil {
		return nil, ErrDomainInvalid
	}
	in := models.DomainMutationInput{Scope: scope, DomainID: domainID, ActorID: actorID, Now: time.Now().UTC(), Policy: s.config.Policy, TargetBinding: models.DomainTargetBinding(deployment)}
	switch kind {
	case "verify":
		return s.repo.QueueVerification(ctx, in)
	case "primary":
		return s.repo.SetPrimary(ctx, in)
	case "remove":
		return s.repo.BeginRemoval(ctx, in)
	}
	return nil, ErrDomainInvalid
}
func (s *ProjectDomainService) Verify(ctx context.Context, a models.ManagementAuthorizationSubject, t models.ManagementAuthorizationTarget, id string) (*models.ProjectDomain, error) {
	return s.mutate(ctx, a, t, id, "verify")
}
func (s *ProjectDomainService) MakePrimary(ctx context.Context, a models.ManagementAuthorizationSubject, t models.ManagementAuthorizationTarget, id string) (*models.ProjectDomain, error) {
	return s.mutate(ctx, a, t, id, "primary")
}
func (s *ProjectDomainService) Remove(ctx context.Context, a models.ManagementAuthorizationSubject, t models.ManagementAuthorizationTarget, id string) (*models.ProjectDomain, error) {
	return s.mutate(ctx, a, t, id, "remove")
}
