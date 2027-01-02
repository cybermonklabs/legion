//go:build testhooks

package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	githubroutes "github.com/sjawhar/envoy/internal/dispatch/github/routes"
)

var gitHubHooksServed = []string{"POST /github/_test/age", "GET /github/_test/authority"}

func gitHubHookDeps(deps core.Deps) githubroutes.HookDeps {
	return githubroutes.HookDeps{ReadBody: core.DecodeJSONTestHook, Begin: (&core.Server{Deps: deps}).Begin}
}

// ModulesTellingGitHub is the module list, whose line of module github gives tell the handlers that it
// builds for each server, so that a test reaches the hot copies of the server it mounted.
func ModulesTellingGitHub(tell func(*githubroutes.Handlers)) []Module {
	table := Modules()
	line := slices.IndexFunc(table, func(module Module) bool { return module.Name == gitHubModule })
	table[line].Build = func(deps core.Deps) Built {
		handlers := gitHubHandlers(deps)
		tell(handlers)
		return gitHubServedBy(handlers, deps)
	}
	return table
}
