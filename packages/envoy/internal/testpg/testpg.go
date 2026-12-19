// Package testpg gives a test that brings its own servers, as a natslive test does with testnats,
// an empty Postgres database and the URL to hand a binary. The caller migrates it itself. URL is
// the helper for a test that may have no server: it takes the one DISPATCH_TEST_DATABASE_URL
// names, or starts a container when that variable is unset. Start is the helper for a TestMain that
// starts one such container for every test of its binary. A test that already holds the URL of
// the server it runs on calls internal/testpg/testdb's DatabaseOn instead, which reads no variable,
// starts nothing and links no testcontainers package. A test of Dispatch's store that wants a
// migrated store rather than a URL calls internal/dispatch/store/storetest instead.
package testpg

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// Image is CI's Postgres service: PostgreSQL 18.6 with pgvector 0.8.7 and pg_textsearch 1.5.1
// preloaded (.github/ci-images.yaml's pgvector-textsearch row). CI's test-arm64 job reads this
// declaration and pulls the image before each leg's bazel test (.github/workflows/ci.yaml, "Pull
// the test container images"), so no test fetches it mid-run; keep it a single-line string
// constant.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6"

// imageEnv names the tag a requires-docker target's Docker holds the image under: a loaded tarball
// records no registry digest, so Image would make that Docker pull, which it cannot.
const imageEnv = "LEGION_TEST_PG_IMAGE"

// loadedImage is the reference a container of Image runs by: the tag imageEnv gives, or Image
// itself where it is unset. A loaded tag ends in the first eight hex of its row's digest
// (bazel/images/tags.bzl). One that does not end in Image's means the target loads another image
// than Image, so its cached pass says nothing of the image testpg's other callers start.
func loadedImage() (string, error) {
	loaded := os.Getenv(imageEnv)
	if loaded == "" {
		return Image, nil
	}
	if want := "-" + Image[strings.LastIndex(Image, ":")+1:][:8]; !strings.HasSuffix(loaded, want) {
		return "", fmt.Errorf("%s is %s, which does not end in %s, the start of Image's digest: the target loads another image than Image (%s)", imageEnv, loaded, want, Image)
	}
	return loaded, nil
}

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
// and dropped from it afterwards: the target's own //bazel/postgres:server when its go_test opts
// into bazel/go/defs.bzl's postgres service, or a developer's own.
// That variable is storetest's own, reused rather than doubled: it is how every Postgres-backed
// Dispatch test is already told which server it has, and a second name would have to be set
// beside it on every job, target and developer's shell for the same answer. Its database path is
// ignored exactly as storetest ignores it: the admin connection uses the postgres database.
//
// With it unset, Image is started as a container (loadedImage) and the whole server ends with the
// test. A developer with a container runtime and no server therefore needs no setup, and a lane
// that has a server needs no runtime.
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

// containerURL starts a server (start) and returns its postgres database's loopback connection
// URL. The container ends with t. command, where given, replaces the image's own command, as a CI
// service's `command:` line does (TestTheTestPostgresLoadsPgTextsearch passes the server's -c
// settings this way).
func containerURL(t testing.TB, command ...string) string {
	t.Helper()
	server, err := start(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	testcontainers.CleanupContainer(t, server.container)
	return server.URL
}

// Server is a Postgres container of Image's (start).
type Server struct {
	// URL is the loopback connection URL of the server's postgres database, as its superuser.
	URL       string
	container testcontainers.Container
}

// Start starts the server URL starts where no server is given, for a TestMain whose tests all
// share it, and returns once Postgres is ready. The caller removes the container with Stop once
// the tests, and their databases' drops, have ended; a start that fails leaves no container.
func Start(ctx context.Context) (*Server, error) {
	return start(ctx, nil)
}

// Stop removes the server's container.
func (s *Server) Stop() error {
	return testcontainers.TerminateContainer(s.container)
}

// start starts Image (loadedImage) and waits for Postgres to finish its first initialization and
// be ready again. command, where not empty, replaces the image's own command; without one, the
// command disables compression, which the pinned image leaves on.
func start(ctx context.Context, command []string) (*Server, error) {
	image, err := loadedImage()
	if err != nil {
		return nil, err
	}
	if len(command) == 0 {
		command = []string{"postgres", "-c", "pg_textsearch.compress_segments=off"}
	}
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        image,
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
	if err != nil {
		return nil, errors.Join(fmt.Errorf("start Postgres: %w", err), testcontainers.TerminateContainer(ctr))
	}
	endpoint, err := ctr.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("read the endpoint of Postgres: %w", err), testcontainers.TerminateContainer(ctr))
	}
	return &Server{URL: "postgres://postgres:test@" + endpoint + "/postgres?sslmode=disable", container: ctr}, nil
}
