//go:build !testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/reviewer"

// testModel answers no model and test hooks off: the production build serves no test model, so
// requestModel refuses every request that names one, and the deployment's own model never answers
// it. Only dispatchd-test, the build with -tags testhooks, serves the models DISPATCH_TEST_MODELS
// lists.
func (s *server) testModel(string) (chosen reviewer.Model, listed, hooksOn bool) {
	return reviewer.Model{}, false, false
}
