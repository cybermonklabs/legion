//go:build testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/reviewer"

// testModel is the test model a request's Dispatch-Test-Model header names: one of
// TestHooks.Models (DISPATCH_TEST_MODELS), listed says the list holds the name, and hooksOn that
// the server's test hooks are on, without which it serves none. The production build's twin
// answers none, with the hooks off.
func (s *server) testModel(name string) (chosen reviewer.Model, listed, hooksOn bool) {
	if !s.deps.TestHooks.Enabled {
		return reviewer.Model{}, false, false
	}
	chosen, listed = s.deps.TestHooks.Models[name]
	return chosen, listed, true
}
