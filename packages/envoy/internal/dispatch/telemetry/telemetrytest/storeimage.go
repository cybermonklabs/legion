// The container half of the store: the store's servers, its reader and the Postgres a test of the
// store runs Dispatch on, where a test runs its own, run in containers through Testcontainers in a
// helper process, internal/eventstoreimage, which owns their start, their waits, their published
// ports, the reader's log and their removal. The test binaries of cmd/dispatch and cmd/listener
// start themselves again, so this package links no testcontainers-go, whose package init each
// start would pay (.github/scripts/testcontainers_links.py): a test binary starts the helper at
// most once, on its first start of a container, and calls it through Go's net/rpc
// (net/rpc/jsonrpc) over its standard input and output. The helper removes every container and
// network it started when its input ends, which it does when this test binary ends, also when it
// is killed, and those of starts still running then; each test's cleanup removes its own before.
//
// A target whose tests start a container this way holds the helper in its data and names its
// runfiles path in TELEMETRY_STORE_IMAGE_HELPER; a test given running servers (EnvOptions,
// DISPATCH_TEST_DATABASE_URL) needs neither.

package telemetrytest

import (
	"cmp"
	"fmt"
	"io"
	"net/rpc"
	"net/rpc/jsonrpc"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The variables DispatchDatabaseURL reads: the Postgres server a test is given
// (internal/dispatch/store/storetest's DatabaseURLEnv and internal/testpg's, spelled here rather
// than imported, since storetest pulls Dispatch's whole store and testpg links testcontainers-go),
// and the tag a requires-docker target's Docker holds testpg.Image under (testpg's imageEnv).
const (
	dispatchDatabaseURLEnv = "DISPATCH_TEST_DATABASE_URL"
	postgresImageEnv       = "LEGION_TEST_PG_IMAGE"
)

// DispatchDatabaseURL is the connection URL of an empty Postgres database of t's own, for a test
// that runs Dispatch beside the store, dropped when t ends and bounded by t's deadline. With
// DISPATCH_TEST_DATABASE_URL set, the database is made on the server it names, as testpg.URL makes
// it; with it unset, the store image helper runs Postgres in a container, internal/testpg's with
// its settings, removed when t ends, and the database is made there. It is testpg.URL without
// testpg, whose container half would link testcontainers-go into the test binary.
func DispatchDatabaseURL(t testing.TB) string {
	t.Helper()
	server := os.Getenv(dispatchDatabaseURLEnv)
	if server == "" {
		started := startContainers(t, helper.StartArgs{Kind: helper.KindPostgres, PostgresImage: os.Getenv(postgresImageEnv)}, "Dispatch's Postgres")
		t.Cleanup(func() { stopContainers(t, started.ID, "Dispatch's Postgres") })
		server = started.PostgresURL
	}
	parsed, err := url.Parse(server)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatalf("the Postgres server's URL (%s, or the image helper's) does not parse", dispatchDatabaseURLEnv)
	}
	parsed.Path = "/postgres"
	return testdb.WithConnectDeadline(t, testdb.DatabaseOn(t, parsed.String(), "", "eventstore"))
}

// imageHelperEnv names the store image helper's path in the test's runfiles, under RUNFILES_DIR,
// else TEST_SRCDIR, as Bazel sets them.
const imageHelperEnv = "TELEMETRY_STORE_IMAGE_HELPER"

// imageHelper is this test binary's store image helper: its process and the net/rpc client over
// its pipes, started by the first store (started, err).
var imageHelper struct {
	mu      sync.Mutex
	started bool
	cmd     *exec.Cmd
	client  *rpc.Client
	err     error
}

// startContainers has the image helper run args, what for its errors, and answers the reply; the
// caller stops it (stopContainers).
func startContainers(t testing.TB, args helper.StartArgs, what string) helper.StartReply {
	t.Helper()
	if os.Getenv("LEGION_TEST_IMAGE_HELPER_ABSENT") == "not-run" && os.Getenv(imageHelperEnv) == "" {
		t.Attr("legion.not_run", "image-helper-absent")
		t.Skip("needs the event-store image helper")
	}
	client, err := imageHelperClient()
	if err != nil {
		t.Fatalf("start %s: %v", what, err)
	}
	var reply helper.StartReply
	if err := client.Call("Helper.Start", args, &reply); err != nil {
		t.Fatalf("start %s: %v", what, err)
	}
	return reply
}

// actContainers has the image helper do args' action to one container of a start it ran (a server
// of a store stopped, killed or started again, or a reader killed), and answers the reply.
func actContainers(t testing.TB, args helper.StartArgs) helper.StartReply {
	t.Helper()
	client, err := imageHelperClient()
	if err != nil {
		t.Fatalf("%s: %v", args.What(), err)
	}
	var reply helper.StartReply
	if err := client.Call("Helper.Act", args, &reply); err != nil {
		t.Fatalf("%s: %v", args.What(), err)
	}
	return reply
}

// stopContainers has the image helper remove what the start that answered id ran, what for its
// errors. A second stop of one id is an error the test reports.
func stopContainers(t testing.TB, id, what string) {
	t.Helper()
	if err := removeContainers(id); err != nil {
		t.Errorf("remove %s (%s): %v", what, id, err)
	}
}

func removeContainers(id string) error {
	client, err := imageHelperClient()
	if err != nil {
		return err
	}
	var removed bool
	return client.Call("Helper.Stop", id, &removed)
}

// imageHelperClient is the client of this test binary's store image helper, which the first call
// starts.
func imageHelperClient() (*rpc.Client, error) {
	imageHelper.mu.Lock()
	defer imageHelper.mu.Unlock()
	if !imageHelper.started {
		imageHelper.started = true
		imageHelper.cmd, imageHelper.client, imageHelper.err = startImageHelper()
	}
	return imageHelper.client, imageHelper.err
}

// startImageHelper starts the store image helper that TELEMETRY_STORE_IMAGE_HELPER names, its
// errors on this process's standard error, and returns a net/rpc client over its pipes.
func startImageHelper() (*exec.Cmd, *rpc.Client, error) {
	path := os.Getenv(imageHelperEnv)
	if path == "" {
		return nil, nil, fmt.Errorf("%s names no store image helper: a target whose tests start the event store in containers holds //packages/envoy/internal/eventstoreimage in its data and names its runfiles path there, and a test given running servers sets TELEMETRY_CLICKHOUSE_URL and TELEMETRY_NATS_URL (EnvOptions)", imageHelperEnv)
	}
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" {
		return nil, nil, fmt.Errorf("%s names %s in the test's runfiles, but neither RUNFILES_DIR nor TEST_SRCDIR is set", imageHelperEnv, path)
	}
	cmd := exec.Command(filepath.Join(root, filepath.FromSlash(path)))
	// No reaper container: the helper removes its own containers when its input ends, and the
	// reaper's image comes from Docker Hub by tag, which the test would pull unpinned.
	cmd.Env = append(os.Environ(), "TESTCONTAINERS_RYUK_DISABLED=true")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("open the store image helper's input: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("open the store image helper's output: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("start the store image helper %s: %w", cmd.Path, err)
	}
	return cmd, jsonrpc.NewClient(helperPipes{stdout, stdin}), nil
}

// helperPipes is the image helper's output and input as the one connection the client uses.
// Closing it closes the helper's input, which ends it.
type helperPipes struct {
	io.Reader
	input io.WriteCloser
}

func (p helperPipes) Write(b []byte) (int, error) { return p.input.Write(b) }
func (p helperPipes) Close() error                { return p.input.Close() }
