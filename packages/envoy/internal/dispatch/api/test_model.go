package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// test_model.go is a test process's choice of model for one request: the Dispatch-Test-Model
// header names one of the models DISPATCH_TEST_MODELS lists (TestHooks.Models, in dispatchd-test),
// and a person's Rewrite of an ask and a person's Define call that model in place of their own
// model group, so one server scores each candidate model. A request that names a test model must
// never be answered by the deployment's own model, so the production build refuses every request
// that carries the header (testModel), as dispatchd-test does on a server whose test hooks are
// off.

// TestModelHeader is the header that names a model of DISPATCH_TEST_MODELS for one request.
const TestModelHeader = "Dispatch-Test-Model"

// testModelRefusal is the refusal of a request whose Dispatch-Test-Model header the server does not
// serve, on each route that reads the header.
var testModelRefusal = apicode.Refusal{Condition: apicode.TestModelUnserved, Code: apicode.TestModelRefused}

// requestModel is the model a request's model calls use: base, the model group of the route, or
// the test model the request's Dispatch-Test-Model header names (testModel), with base's bounds. A
// request with the header is refused when the server runs without its test hooks, which every
// server of the production build does, and when the header names a model DISPATCH_TEST_MODELS does
// not list.
func (s *server) requestModel(r *http.Request, base reviewer.Model) (reviewer.Model, error) {
	name := strings.TrimSpace(r.Header.Get(TestModelHeader))
	if name == "" {
		return base, nil
	}
	chosen, listed, hooksOn := s.testModel(name)
	switch {
	case !hooksOn:
		return reviewer.Model{}, errorf(apicode.TestModelRefused,
			"the %s header names a test model, and this server runs without its test hooks: only dispatchd-test, built with -tags testhooks, serves one", TestModelHeader)
	case !listed:
		return reviewer.Model{}, errorf(apicode.TestModelRefused,
			"the %s header names %q, which DISPATCH_TEST_MODELS does not list", TestModelHeader, name)
	}
	base.Model, base.Pace = chosen.Model, chosen.Pace
	return base, nil
}
