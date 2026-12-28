package telemetrytest

import (
	"net/url"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const dispatchDatabaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

func DispatchDatabaseURL(t testing.TB) string {
	t.Helper()
	server := os.Getenv(dispatchDatabaseURLEnv)
	if server == "" {
		t.Fatalf("%s is unset, so there is no Postgres to run the test against: run bazel test <the test's target>, whose postgres service (services = [\"postgres\"] in its BUILD.bazel) starts one and sets the variable", dispatchDatabaseURLEnv)
	}
	parsed, err := url.Parse(server)
	if err != nil {
		t.Fatalf("the Postgres server's URL (%s) does not parse", dispatchDatabaseURLEnv)
	}
	parsed.Path = "/postgres"
	return testdb.WithConnectDeadline(t, testdb.DatabaseOn(t, parsed.String(), "", "eventstore"))
}
