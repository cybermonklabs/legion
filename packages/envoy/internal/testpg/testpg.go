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

// That variable is storetest's own, reused rather than doubled: it is how every Postgres-backed
// Dispatch test is already told which server it has, and a second name would have to be set
// beside it on every job, target and developer's shell for the same answer. Its database path is
// ignored exactly as storetest ignores it: the admin connection uses the postgres database.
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

// databaseOn creates a database of this test's own on the server raw names, and drops it when the
// test ends: testdb.DatabaseOn over that server's postgres database, as storetest's admin
// connection uses it.
func databaseOn(t testing.TB, raw string) string {
	t.Helper()
	server, err := url.Parse(raw)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatalf("%s does not parse", databaseURLEnv)
	}
	server.Path = "/postgres"
	return testdb.DatabaseOn(t, server.String(), "", "testpg")
}
