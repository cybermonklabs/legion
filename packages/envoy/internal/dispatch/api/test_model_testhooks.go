//go:build testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/reviewer"

func (s *server) testModel(name string) (chosen reviewer.Model, listed, hooksOn bool) {
	if !s.deps.TestHooks.Enabled {
		return reviewer.Model{}, false, false
	}
	chosen, listed = s.deps.TestHooks.Models[name]
	return chosen, listed, true
}
