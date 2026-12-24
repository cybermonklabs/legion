//go:build !testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/reviewer"

func (s *server) testModel(string) (chosen reviewer.Model, listed, hooksOn bool) {
	return reviewer.Model{}, false, false
}
