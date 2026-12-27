package testpg

import (
	"net/url"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442"

const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

const noServer = databaseURLEnv + " is unset, so there is no Postgres to run the test against: " +
	"run bazel test <the test's target>, whose postgres service (services = [\"postgres\"] in its BUILD.bazel) starts one and sets the variable. " +
	"In a Legion pod with legion-testpg on PATH, start the pod's own server (legion-testpg ensure) and set " + databaseURLEnv + " to the URL LEGION_TEST_PG_DSN names."

func URL(t testing.TB) string {
	t.Helper()
	server := os.Getenv(databaseURLEnv)
	if server == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatalf("this Bazel test's target lost its Postgres server: %s", noServer)
		}
		testdb.SkipOutsideCI(t, "%s", noServer)
	}
	return databaseOn(t, server)
}

func databaseOn(t testing.TB, raw string) string {
	t.Helper()
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("%s does not parse", databaseURLEnv)
	}
	server.Path = "/postgres"
	return testdb.DatabaseOn(t, server.String(), "", "testpg")
}
