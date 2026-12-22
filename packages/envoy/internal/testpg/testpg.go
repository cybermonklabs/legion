// Package testpg gives a test that brings its own servers, as a natslive test does with testnats,
// an empty Postgres database and the URL to hand a binary. The caller migrates it itself. URL
// takes the server DISPATCH_TEST_DATABASE_URL names, which a target's postgres service
// (services = ["postgres"], //bazel/postgres:server) sets, and starts none. A test that already
// holds the URL of the server it runs on calls internal/testpg/testdb's DatabaseOn instead, which
// reads no variable. A test of Dispatch's store that wants a migrated store rather than a URL calls
// internal/dispatch/store/storetest instead.
package testpg

import (
	"net/url"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// Image is the pgvector-textsearch image: PostgreSQL 18.6 with pgvector 0.8.7 and pg_textsearch
// 1.5.1 preloaded (.github/ci-images.yaml's pgvector-textsearch row). No Go test starts it;
// //packages/envoy/scripts:dev_postgres_runtime_test starts the same image from dev-postgres.sh's
// pin. CI's test-arm64 job reads this declaration and pulls the image before each leg's bazel test
// (.github/workflows/ci.yaml, "Pull the test container images"), and
// .github/scripts/check-ci-images.sh holds the //bazel/images:ci_pgvector_textsearch loader's tag to
// it; keep it a single-line string constant.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442"

// databaseURLEnv names the Postgres server a test is given. It is spelled here rather than taken
// from internal/dispatch/store/storetest, which declares the same name as DatabaseURLEnv:
// importing that package would pull Dispatch's whole store, and with it its dependency tree, into
// every module that builds this one — among them packages/envoy/infra, whose go.work.sum would
// grow for a test helper's one string. The two must stay in step; they are one variable with one
// meaning, "the Postgres server this lane provides".
const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// noServer is what URL says where DISPATCH_TEST_DATABASE_URL is unset.
const noServer = databaseURLEnv + " is unset, so there is no Postgres to run the test against: " +
	"run bazel test <the test's target>, whose postgres service (services = [\"postgres\"] in its BUILD.bazel) starts one and sets the variable. " +
	"In a Legion pod with legion-testpg on PATH, start the pod's own server (legion-testpg ensure) and set " + databaseURLEnv + " to the URL LEGION_TEST_PG_DSN names."

// URL returns the loopback connection URL of an empty Postgres database of this test's own,
// dropped when the test ends, created on the server DISPATCH_TEST_DATABASE_URL names and dropped
// from it afterwards: the target's own //bazel/postgres:server when its go_test opts into
// bazel/go/defs.bzl's postgres service, or a job's Postgres service.
// That variable is storetest's own, reused rather than doubled: it is how every Postgres-backed
// Dispatch test is already told which server it has, and a second name would have to be set
// beside it on every job, target and developer's shell for the same answer. Its database path is
// ignored exactly as storetest ignores it: the admin connection uses the postgres database.
//
// With the variable unset, URL fails the test under Bazel, whose target has lost its server, and
// on GitHub Actions, where a skip would be a pass that tested nothing and the remote cache would
// keep it (testdb.SkipOutsideCI); elsewhere it skips the test, saying how to give it a server.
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
