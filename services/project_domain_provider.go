package services

import (
	"context"
	"github.com/osmansam/autotableGo/models"
	"time"
)

type DomainProvider interface {
	Attach(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error)
	Inspect(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error)
	Verify(context.Context, models.DomainDeploymentTarget, string) (models.ProviderDomainState, error)
	Detach(context.Context, models.DomainDeploymentTarget, string) error
}
type DomainSecretResolver func(string) (string, error)
type DomainProviderError struct {
	Code       string
	Permanent  bool
	Ambiguous  bool
	RetryAfter time.Duration
}

func (e *DomainProviderError) Error() string { return "domain provider: " + e.Code }
