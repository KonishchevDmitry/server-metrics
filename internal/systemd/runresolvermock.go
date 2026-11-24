package systemd

import (
	"context"
	"fmt"

	"github.com/samber/mo"
)

type runResolverMock struct {
	scopes map[string]mo.Option[string]
}

func NewRunResolverMock(scopes map[string]mo.Option[string]) RunResolver {
	return &runResolverMock{scopes: scopes}
}

func (r *runResolverMock) Resolve(ctx context.Context, scope string) (mo.Option[string], error) {
	service, ok := r.scopes[scope]
	if !ok {
		return service, fmt.Errorf("Invalid scope: %q", scope)
	}
	return service, nil
}

func (r *runResolverMock) Close() {
}
