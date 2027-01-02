package app

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	githubroutes "github.com/sjawhar/envoy/internal/dispatch/github/routes"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const gitHubModule = "github"

var gitHubServed = append([]string{
	"GET /me/github-account", "DELETE /me/github-account", "GET /repositories/{owner}/{repo}/app-installation",
	"GET /repositories/{owner}/{repo}/snippet", "GET /snippets",
}, gitHubHooksServed...)

func gitHub(deps core.Deps) Built { return gitHubServedBy(gitHubHandlers(deps), deps) }

func gitHubHandlers(deps core.Deps) *githubroutes.Handlers {
	var pool *store.Pool
	if deps.Store != nil {
		pool = deps.Store.Pool
	}
	return githubroutes.New(githubroutes.Deps{
		Pool: pool, App: deps.GitHub, Connections: deps.GitHubConnections, OAuth: deps.GitHubOAuth,
		Clock: deps.Clock, Logger: deps.Logger,
		NamesRepository: issues.ProjectsNameRepository,
		AuthSpan:        func(ctx context.Context) func() { return core.AuthTimeOf(ctx).Span() },
		RouteName:       core.RouteName,
		ShuttingDown:    core.ErrShuttingDown,
		OnContextEnd:    core.OnContextEnd,
		Hooks:           gitHubHookDeps(deps),
	})
}

func gitHubServedBy(handlers *githubroutes.Handlers, deps core.Deps) Built {
	return Built{
		Operations: handlers.Bindings(),
		Background: func(background *api.Background) {
			handlers.Join(background.CountWork, deps.Metrics)
			background.RunGitHubSnippetEvictions = handlers.RunSnippetEvictions
		},
	}
}
