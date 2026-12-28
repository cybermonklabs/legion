// Package routes serves github's operations: it turns a request into a call of package github, which
// holds the statements and the rules.
package routes

import (
	"context"
	"net/http"

	ops "github.com/sjawhar/envoy/dispatchops/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Deps struct {
	// Pool is nil on a server without a database, whose routes that read one refuse.
	Pool *store.Pool
	App  *githubapp.Client
	// Connections is nil where the deployment links no GitHub account: every reader then sees
	// public source alone.
	Connections *github.Connections
	// OAuth is nil where the deployment has no GitHub sign-in to refresh or revoke a token with.
	OAuth *githuboauth.Client
	// ReadHookBody reads a test hook's JSON body into value and refuses a member that value does not
	// declare. The server's own hooks read theirs with the same function.
	ReadHookBody func(r *http.Request, value any) error
	// NamesRepository reports whether a project of sees names repository. Issues answers it, a subject
	// that github stands below, so the composition hands it in.
	NamesRepository func(ctx context.Context, q store.Queryer, sees []string, repository string) (bool, error)
	// Snippets is nil outside tests.
	Snippets *SnippetHooks
}

// Handlers serves github's operations and runs the eviction loop over the one snippet cache that
// both use.
type Handlers struct {
	deps     Deps
	snippets *snippetFiles
}

func New(deps Deps) *Handlers {
	hooks := deps.Snippets
	if hooks == nil {
		hooks = &SnippetHooks{}
	}
	snippets := newSnippetFiles(hooks)
	// A composition with no database only lists the routes, and leaves the test's handle alone.
	if deps.Pool != nil {
		hooks.cache = snippets
	}
	return &Handlers{deps: deps, snippets: snippets}
}

func (h *Handlers) Bindings() []routing.Binding {
	hooks := routing.Hooks{}
	return []routing.Binding{
		routing.Bind(ops.GetAccount, h.getAccount, hooks),
		routing.Bind(ops.DisconnectAccount, h.disconnectAccount, hooks),
		routing.Bind(ops.GetSnippet, h.getSnippet, hooks),
		routing.Bind(ops.GetAppInstallation, h.getAppInstallation, hooks),
		routing.Bind(ops.AgeState, h.ageState, hooks).WithInputReader(h.readAging),
		routing.Bind(ops.ReadAuthority, h.readAuthority, hooks).WithInputReader(readAuthorityQuery),
	}
}

func (h *Handlers) pool() (*store.Pool, error) {
	if h.deps.Pool == nil {
		return nil, routing.Errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	return h.deps.Pool, nil
}
