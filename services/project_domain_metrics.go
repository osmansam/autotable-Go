package services

import (
	"context"
	"errors"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/observability"
	"github.com/osmansam/autotableGo/repositories"
	"time"
)

type domainQueryCountKey struct{}

func countDomainQuery(ctx context.Context) {
	if n, ok := ctx.Value(domainQueryCountKey{}).(*int); ok {
		*n++
	}
}
func recordDomainRouting(kind string, n int, err error, started time.Time) {
	outcome := "success"
	switch {
	case errors.Is(err, repositories.ErrDomainNotFound):
		outcome = "not_found"
	case errors.Is(err, ErrDomainRuntimeUnauthorized):
		outcome = "unauthorized"
	case err != nil:
		outcome = "unavailable"
	}
	observability.RecordDomainResolve(kind, outcome, n, time.Since(started))
}

type measuredDomainProvider struct{ DomainProvider }

func measureDomainProvider(operation string, started time.Time, err error) {
	outcome := "success"
	if err != nil {
		outcome = "ambiguous"
		var pe *DomainProviderError
		if errors.As(err, &pe) {
			switch {
			case pe.Ambiguous:
			case pe.Permanent:
				outcome = "permanent"
			default:
				outcome = "retry"
			}
		}
	}
	observability.RecordDomainProvider(operation, outcome, time.Since(started))
}
func (p measuredDomainProvider) Attach(c context.Context, t models.DomainDeploymentTarget, h string) (s models.ProviderDomainState, e error) {
	defer func(start time.Time) { measureDomainProvider("attach", start, e) }(time.Now())
	return p.DomainProvider.Attach(c, t, h)
}
func (p measuredDomainProvider) Inspect(c context.Context, t models.DomainDeploymentTarget, h string) (s models.ProviderDomainState, e error) {
	defer func(start time.Time) { measureDomainProvider("inspect", start, e) }(time.Now())
	return p.DomainProvider.Inspect(c, t, h)
}
func (p measuredDomainProvider) Verify(c context.Context, t models.DomainDeploymentTarget, h string) (s models.ProviderDomainState, e error) {
	defer func(start time.Time) { measureDomainProvider("verify", start, e) }(time.Now())
	return p.DomainProvider.Verify(c, t, h)
}
func (p measuredDomainProvider) Detach(c context.Context, t models.DomainDeploymentTarget, h string) (e error) {
	defer func(start time.Time) { measureDomainProvider("detach", start, e) }(time.Now())
	return p.DomainProvider.Detach(c, t, h)
}
