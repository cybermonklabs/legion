//go:build testhooks

package experiments_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

type ExperimentTestServerOptions struct {
	Store       *store.Store
	Telemetry   *telemetry.Reader
	Experiments api.ExperimentSettings
	Membership  core.ExperimentMembershipCoverage
	Clock       clock.Clock
}

// ExperimentTestServer holds the shared fixture's servers that the tests of experiments use. TestMain's
// file sets each of them.
var ExperimentTestServer struct {
	Mount              func(testing.TB, ExperimentTestServerOptions) (http.Handler, *store.Store, core.Deps)
	Direct             func(core.Deps) *api.ServerForTest
	WithAdmittedCaller func(testing.TB, *api.ServerForTest, *http.Request) *http.Request
	SeedMember         func(testing.TB, *store.Store, core.Deps, string, string, string)
	RefusalOf          func(*testing.T, *httptest.ResponseRecorder) (string, string)
}
