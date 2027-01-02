// Package routes serves github's operations: it turns a request into a call of package github, which
// holds the statements and the rules, and keeps the hot copies of the files that the snippet
// operations answer.
package routes

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	ops "github.com/sjawhar/envoy/dispatchops/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Deps is what the server gives github's handlers.
//
// Pool is nil on a server with no database, whose routes that read one refuse. Connections is nil
// where the deployment links no GitHub account, so every reader sees public source alone, and OAuth
// where it has no GitHub sign-in to refresh or revoke a token with. A nil Logger is the default one.
//
// NamesRepository reports whether a project of sees names repository. Issues, a subject above github,
// answers it, so the composition hands it in. AuthSpan counts the time until its stop as the
// request's authentication time. RouteName is the name of the route that serves the request.
// ShuttingDown is what the server refuses with once it takes no new work, and OnContextEnd runs
// callback when ctx ends, until its stop, which waits for a callback that runs. Hooks is what the test
// hooks need, in a build that holds them.
type Deps struct {
	Pool            *store.Pool
	App             *githubapp.Client
	Connections     *github.Connections
	OAuth           *githuboauth.Client
	Clock           clock.Clock
	Logger          *slog.Logger
	NamesRepository func(ctx context.Context, q store.Queryer, sees []string, repository string) (bool, error)
	AuthSpan        func(ctx context.Context) (stop func())
	RouteName       func(ctx context.Context) string
	ShuttingDown    error
	OnContextEnd    func(ctx context.Context, callback func()) (stop func())
	Hooks           HookDeps
}

// Handlers serves github's operations and runs the eviction loop over the one store of hot copies
// that the snippet operations read.
type Handlers struct {
	deps     Deps
	snippets *snippetFiles
	waits    *metrics.FixedHistogram
}

// New is the handlers of one server with deps.
func New(deps Deps) *Handlers {
	return &Handlers{deps: deps, snippets: newSnippetFiles(deps.ShuttingDown, deps.OnContextEnd)}
}

// Join puts the handlers' reads of GitHub, which go on after the request that started them, in the
// server's background before it serves. countWork has the server's shutdown stop and join work, and
// answers the context that ends when the shutdown waits no longer. A nil registry keeps no metric.
func (h *Handlers) Join(countWork func(kind string, work *duty.Work) (exit context.Context), registry *metrics.Registry) {
	h.snippets.exit = countWork("fetches", &h.snippets.running)
	if registry != nil {
		h.waits = registerSnippetWaitSeconds(registry)
	}
}

// Bindings binds each of github's operations to its handler.
func (h *Handlers) Bindings() []routing.Binding {
	hooks := routing.Hooks{}
	return append([]routing.Binding{
		routing.BindDecoded(ops.GetAccount, h.getAccount, hooks),
		routing.BindDecoded(ops.DisconnectAccount, h.disconnectAccount, hooks),
		routing.BindDecoded(ops.GetAppInstallation, h.getAppInstallation, hooks),
		routing.BindDecoded(ops.GetRepositorySnippet, h.getRepositorySnippet, hooks),
		routing.BindDecoded(ops.GetSnippets, h.getSnippets, hooks),
	}, h.testHookBindings()...)
}

func (h *Handlers) pool() (*store.Pool, error) {
	if h.deps.Pool == nil {
		return nil, apicode.Refuse(apicode.DatabaseUnavailable, "database unavailable")
	}
	return h.deps.Pool, nil
}

func (h *Handlers) log() *slog.Logger {
	if h.deps.Logger == nil {
		return slog.Default()
	}
	return h.deps.Logger
}
