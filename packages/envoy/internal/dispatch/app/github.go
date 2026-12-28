package app

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	githubroutes "github.com/sjawhar/envoy/internal/dispatch/github/routes"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHub is github's line of the module list. hooks is nil but in a test.
func GitHub(hooks *githubroutes.SnippetHooks) Module {
	return Module{Name: "github", Build: func(deps api.Deps) Built {
		var pool *store.Pool
		if deps.Store != nil {
			pool = deps.Store.Pool
		}
		handlers := githubroutes.New(githubroutes.Deps{
			Pool: pool, App: deps.GitHub, Connections: deps.GitHubConnections, OAuth: deps.GitHubOAuth,
			ReadHookBody: api.DecodeJSONTestHook, NamesRepository: issues.ProjectsNameRepository, Snippets: hooks,
		})
		return Built{
			Operations: handlers.Bindings(),
			Frozen:     map[api.HandlerKey]http.HandlerFunc{"github.app-installation": handlers.FrozenAppInstallation},
			Background: func(background *api.Background) { background.RunGitHubSnippetEvictions = handlers.RunSnippetEvictions },
		}
	}}
}
