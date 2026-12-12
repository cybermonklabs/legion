// Package testpg gives a test that brings its own servers, as a natslive test does with testnats,
// an empty Postgres database and the URL to hand a binary. The caller migrates it itself. URL is
// the helper for a test that may have no server: it takes the one DISPATCH_TEST_DATABASE_URL
// names, or starts a container when that variable is unset. Server is the helper for a test that
// needs a server of its own whatever the lane provides: it always starts the container. A test
// that already holds the URL of the server it runs on calls internal/testpg/testdb's DatabaseOn
// instead, which reads no variable, starts nothing and links no testcontainers package. A test of
// Dispatch's store that wants a migrated store rather than a URL calls
// internal/dispatch/store/storetest instead.
package testpg

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// Image is CI's Postgres service: PostgreSQL 18.6 with pgvector 0.8.7 and pg_textsearch 1.5.1
// preloaded (.github/ci-images.yaml's pgvector-textsearch row). The envoy-infra-go job pulls it
// before the natslive tests run, so a test does not fetch it in the middle of a lane.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:64a2ade09b1bf637379a33e12fac971605d4ff6e0e3a7eba02ef3006c855b215"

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
// — the Postgres service the envoy-go job of .github/workflows/ci.yaml already runs — and
// dropped from it afterwards. That variable is
// storetest's own, reused rather than doubled: it is how every Postgres-backed Dispatch test is
// already told which server CI provides, and a second name would have to be set beside it on every
// job and in every developer's shell for the same answer. Its database path is ignored exactly as
// storetest ignores it: the admin connection uses the postgres database.
//
// With it unset, Image is started as a container and the whole server ends with the test. A
// developer with a container runtime and no server therefore needs no setup, and a lane that has
// a server needs no runtime.
func URL(t testing.TB) string {
	t.Helper()
	if server := os.Getenv(databaseURLEnv); server != "" {
		return databaseOn(t, server)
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

// containerURL is Server's URL for URL's caller, failing t when the container does not start.
// command, where given, replaces the image's own command, as Server's does.
func containerURL(t testing.TB, command ...string) string {
	t.Helper()
	server, err := Server(t, command...)
	if err != nil {
		t.Fatal(err)
	}
	return server
}

// Server starts Image as a server of t's own, waits for Postgres to finish its first
// initialization and be ready again, and returns its postgres database's loopback connection URL,
// to hand testdb.DatabaseOn. It reads no variable: DISPATCH_TEST_DATABASE_URL never stands in for
// it. The container ends with t. An error says what did not start, so a caller that must not fail
// t, such as a runtime proof that records a missing server as unknown, can report it. command,
// where given, replaces the image's own command, as a CI service's `command:` line does
// (TestTheTestPostgresLoadsPgTextsearch passes the server's -c settings this way). Without one,
// compression is disabled explicitly rather than relying on the image's sample configuration.
func Server(t testing.TB, command ...string) (string, error) {
	t.Helper()
	if len(command) == 0 {
		command = []string{"postgres", "-c", "pg_textsearch.compress_segments=off"}
	}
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
		return "", fmt.Errorf("start Postgres: %w", err)
	}
	endpoint, err := container.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		return "", fmt.Errorf("Postgres endpoint: %w", err)
	}
	return (&url.URL{Scheme: "postgres", User: url.UserPassword("postgres", "test"), Host: endpoint, Path: "/postgres", RawQuery: "sslmode=disable"}).String(), nil
}
