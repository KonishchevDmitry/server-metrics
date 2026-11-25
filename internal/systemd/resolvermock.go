package systemd

import (
	"context"
	"fmt"

	"github.com/samber/mo"
)

type resolverMock struct {
	runScopes map[string]mo.Option[string]
}

func NewResolverMock(runScopes map[string]mo.Option[string]) Resolver {
	return &resolverMock{runScopes: runScopes}
}

func (r *resolverMock) ResolveRun(ctx context.Context, scope string) (mo.Option[string], error) {
	executable, ok := r.runScopes[scope]
	if !ok {
		return executable, fmt.Errorf("Invalid scope: %q", scope)
	}
	return executable, nil
}

func (r *resolverMock) Close() {
}
