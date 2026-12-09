// Package testpg gives a test that brings its own servers, as a natslive test does with testnats,
// an empty Postgres database and the URL to hand a binary. The caller migrates it itself. URL is
// the helper for a test that may have no server: it takes the one DISPATCH_TEST_DATABASE_URL
// names, or, outside Bazel, starts a container when that variable is unset. A test that already
// holds the URL of the server it runs on calls internal/testpg/testdb's DatabaseOn instead, which
// reads no variable, starts nothing and links no testcontainers package. A test of Dispatch's store
// that wants a migrated store rather than a URL calls internal/dispatch/store/storetest instead.
package testpg

import (
	"context"
	"net/url"
	"os"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// Image is the Postgres image for tests outside Bazel: PostgreSQL 18.6 with pgvector 0.8.7 and
// pg_textsearch 1.5.1 preloaded (.github/ci-images.yaml's pgvector-textsearch row).
// URL starts it only outside Bazel, which no CI job is.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037"

// databaseURLEnv names the Postgres server a test may be given instead of starting one. It is
// spelled here rather than taken from internal/dispatch/store/storetest, which declares the same
// name as DatabaseURLEnv: importing that package would pull Dispatch's whole store, and with it
// its dependency tree, into every module that builds this one — among them packages/envoy/infra,
// whose go.work.sum would grow for a test helper's one string. The two must stay in step; they
// are one variable with one meaning, "the Postgres server this lane provides".
const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// URL returns the loopback connection URL of an empty Postgres database of this test's own,
// dropped when the test ends. It is reached two ways.
//
// With DISPATCH_TEST_DATABASE_URL set, the database is created on the server that variable names
// — under bazel test the target's own //bazel/postgres:server, which bazel/go/defs.bzl's postgres
// service starts and names there — and dropped from it afterwards. That variable is
// storetest's own, reused rather than doubled: it is how every Postgres-backed Dispatch test is
// already told which server it has, and a second name would have to be set beside it on every
// target and in every developer's shell for the same answer. Its database path is ignored exactly
// as storetest ignores it: the admin connection uses the postgres database.
//
// With it unset outside Bazel, as on a developer's box, Image is started as a container and the
// whole server ends with the test, so a developer with a container runtime and no server needs no
// setup. Under bazel test, which sets TEST_SRCDIR, a target with no server is one whose go_test
// names no postgres service, and no container starts: the test skips outside CI and fails on
// GitHub Actions, naming the service (testdb.SkipOutsideCI).
func URL(t testing.TB) string {
	t.Helper()
	if server := os.Getenv(databaseURLEnv); server != "" {
		return databaseOn(t, server)
	}
	if os.Getenv("TEST_SRCDIR") != "" {
		testdb.SkipOutsideCI(t, "%s is unset under bazel test, so the test has no Postgres server: give its go_test "+
			"services = [\"postgres\"] (bazel/go/defs.bzl), which starts //bazel/postgres:server in the target and names it in %s; "+
			"testpg starts a container only outside Bazel", databaseURLEnv, databaseURLEnv)
	}
	return containerURL(t)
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

// containerURL starts Image, waits for Postgres to finish its first initialization and be ready
// again, and returns its postgres database's loopback connection URL. The container ends with t.
// command, where given, replaces the image's own command, as a CI service's `command:` line does
// (TestTheTestPostgresLoadsPgTextsearch passes the server's -c settings this way).
func containerURL(t testing.TB, command ...string) string {
	t.Helper()
	ctx := context.Background()
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        Image,
			Cmd:          command,
			ExposedPorts: []string{"5432/tcp"},
			Env:          map[string]string{"POSTGRES_PASSWORD": "test"},
			// The data directory's parent on tmpfs leaves no anonymous volume behind (the image
			// declares one at /var/lib/postgresql, and its PostgreSQL 18 entrypoint refuses a mount at
			// the old /var/lib/postgresql/data), and with it the server fits in two CPUs and 2 GiB, as
			// every container the repository's tests start is capped on a shared host; tmpfs counts
			// against that memory.
			Tmpfs: map[string]string{"/var/lib/postgresql": "rw"},
			HostConfigModifier: func(hostConfig *container.HostConfig) {
				hostConfig.NanoCPUs = 2_000_000_000
				hostConfig.Memory = 2 << 30
			},
			WaitingFor: wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
		},
		Started: true,
	})
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start Postgres: %v", err)
	}
	endpoint, err := container.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		t.Fatalf("Postgres endpoint: %v", err)
	}
	return "postgres://postgres:test@" + endpoint + "/postgres?sslmode=disable"
}
