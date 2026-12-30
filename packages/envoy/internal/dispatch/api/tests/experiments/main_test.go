//go:build testhooks

package experiments_test

import (
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	ExperimentTestServer.Mount = func(t testing.TB, options ExperimentTestServerOptions) (http.Handler, *store.Store, core.Deps) {
		handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			Store: options.Store, Telemetry: options.Telemetry, Experiments: options.Experiments, Clock: options.Clock,
		})
		deps.ExperimentMembership = options.Membership
		served.Deps.ExperimentMembership = options.Membership
		return handler, database, deps
	}
	ExperimentTestServer.Direct = testserver.DirectServer
	ExperimentTestServer.WithAdmittedCaller = testserver.WithAdmittedCaller
	ExperimentTestServer.SeedMember = testserver.SeedMember
	ExperimentTestServer.RefusalOf = testserver.RefusalOf
}

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
}
