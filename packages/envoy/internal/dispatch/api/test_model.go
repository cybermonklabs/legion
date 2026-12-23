package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// TestModelHeader is the header that names a model of DISPATCH_TEST_MODELS for one request.
const TestModelHeader = "Dispatch-Test-Model"

var testModelRefusal = apicode.Refusal{Condition: apicode.TestModelUnserved, Code: apicode.TestModelRefused}

func (s *server) requestModel(r *http.Request, base reviewer.Model) (reviewer.Model, error) {
	name := strings.TrimSpace(r.Header.Get(TestModelHeader))
	if name == "" {
		return base, nil
	}
	if !s.deps.TestHooksEnabled {
		return reviewer.Model{}, errorf(apicode.TestModelRefused,
			"the %s header names a test model, and this server runs without its test hooks (DISPATCH_TEST_HOOKS=1)", TestModelHeader)
	}
	chosen, ok := s.deps.TestModels[name]
	if !ok {
		return reviewer.Model{}, errorf(apicode.TestModelRefused,
			"the %s header names %q, which DISPATCH_TEST_MODELS does not list", TestModelHeader, name)
	}
	base.Model, base.Pace = chosen.Model, chosen.Pace
	return base, nil
}
