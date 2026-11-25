package systemd

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/coreos/go-systemd/v22/dbus"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/samber/mo"
)

var (
	// The scope name is boot time unique, so can be cached safely.
	// https://github.com/systemd/systemd/blob/781d9d0789379d1ea1f2ecefb804d41e9c8b6c38/src/run/run.c#L1600-L1633
	RunScopeRegex = regexp.MustCompile(`^run-p[0-9]+-i[0-9]+\.scope$`)

	knownRunBinaries = []string{
		// Podman's Netavark starts Aardvark DNS via systemd-run scope unit:
		// https://github.com/containers/netavark/blob/16b6ba346dead2de353c63408c08221e0df65644/src/dns/aardvark.rs#L112-L169
		"aardvark-dns",
	}
)

type Resolver interface {
	ResolveRun(ctx context.Context, scope string) (mo.Option[string], error)
	Close()
}

type resolver struct {
	lock       sync.Mutex
	connection mo.Option[*dbus.Conn]

	runScopesCache *lru.Cache[string, mo.Option[string]]
}

func NewResolver() Resolver {
	runScopesCache, err := lru.New[string, mo.Option[string]](10)
	if err != nil {
		panic(err)
	}
	return &resolver{runScopesCache: runScopesCache}
}

func (r *resolver) ResolveRun(ctx context.Context, scope string) (mo.Option[string], error) {
	var none mo.Option[string]
	if !RunScopeRegex.MatchString(scope) {
		return none, errors.New("invalid systemd-run scope")
	}

	if executable, ok := r.runScopesCache.Get(scope); ok {
		return executable, nil
	}

	connection, err := r.getConnection()
	if err != nil {
		return none, err
	}

	var description string
	if property, err := connection.GetUnitPropertyContext(ctx, scope, "Description"); err != nil {
		return none, err
	} else if err := property.Value.Store(&description); err != nil {
		return none, fmt.Errorf("invalid unit description: %w", err)
	}

	var executable mo.Option[string]
	// Example: `[systemd-run] /usr/libexec/podman/aardvark-dns --config /run/containers/networks/aardvark-dns -p 53 run`
	if command, ok := strings.CutPrefix(description, "[systemd-run] "); ok {
		executablePath, _, _ := strings.Cut(command, " ")
		executableName := path.Base(executablePath)
		if slices.Contains(knownRunBinaries, executableName) {
			executable = mo.Some(executableName)
		}
	}

	r.runScopesCache.Add(scope, executable)
	return executable, nil
}

func (r *resolver) Close() {
	r.lock.Lock()
	defer r.lock.Unlock()

	if connection, ok := r.connection.Get(); ok {
		connection.Close()
		r.connection = mo.None[*dbus.Conn]()
	}
}

func (r *resolver) getConnection() (*dbus.Conn, error) {
	r.lock.Lock()
	defer r.lock.Unlock()

	if connection, ok := r.connection.Get(); ok {
		if connection.Connected() {
			return connection, nil
		}
		connection.Close()
		r.connection = mo.None[*dbus.Conn]()
	}

	connection, err := dbus.NewSystemConnectionContext(context.Background())
	if err != nil {
		return nil, err
	}

	r.connection = mo.Some(connection)
	return connection, nil
}
