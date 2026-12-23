// The container half of the store: the store's servers and its reader, where a test runs its own,
// run in containers through Testcontainers in a helper process, internal/eventstoreimage, which
// owns their start, their waits, their addresses, the reader's log and their removal. The test
// binaries of cmd/dispatch and cmd/listener start themselves again, so this package links no
// testcontainers-go, whose package init each start would pay (.github/scripts/testcontainers_links.py):
// a test binary starts the helper at most once, on its first start of a container, and calls it
// through Go's net/rpc (net/rpc/jsonrpc) over its standard input and output. The helper removes
// every container and network it started when its input ends, which it does when this test binary
// ends, also when it is killed, and those of starts still running then; each test's cleanup
// removes its own before. The Postgres a test of the store runs Dispatch on is the one its target's
// postgres service starts (DispatchDatabaseURL), in no container.
//
// A target whose tests start a container this way holds the helper in its data and names its
// runfiles path in TELEMETRY_STORE_IMAGE_HELPER; a test given running servers (EnvOptions) needs
// neither.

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

// dispatchDatabaseURLEnv names the Postgres server a test is given: internal/dispatch/store/storetest's
// DatabaseURLEnv and internal/testpg's, spelled here rather than imported, since storetest pulls
// Dispatch's whole store and internal/dispatch reaches internal/testpg only through its testdb
// (.golangci-boundaries.yml).
const dispatchDatabaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// noDispatchDatabase is what DispatchDatabaseURL says where DISPATCH_TEST_DATABASE_URL is unset,
// in the words of internal/testpg's URL.
const noDispatchDatabase = dispatchDatabaseURLEnv + " is unset, so there is no Postgres to run the test against: " +
	"run bazel test <the test's target>, whose postgres service (services = [\"postgres\"] in its BUILD.bazel) starts one and sets the variable. " +
	"In a Legion pod with legion-testpg on PATH, start the pod's own server (legion-testpg ensure) and set " + dispatchDatabaseURLEnv + " to the URL LEGION_TEST_PG_DSN names."

// DispatchDatabaseURL is the connection URL of an empty Postgres database of t's own, for a test
// that runs Dispatch beside the store, dropped when t ends and bounded by t's deadline, made on the
// server DISPATCH_TEST_DATABASE_URL names, as internal/testpg's URL makes it: the target's own
// //bazel/postgres:server (services = ["postgres"]), whose settings Dispatch's processes need
// (bazel/postgres/pg_server.sh). With the variable unset it fails t under Bazel, whose target has
// lost its server, and on GitHub Actions (testdb.SkipOutsideCI), and skips t elsewhere.
func DispatchDatabaseURL(t testing.TB) string {
	t.Helper()
	server := os.Getenv(dispatchDatabaseURLEnv)
	if server == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatalf("this Bazel test's target lost its Postgres server: %s", noDispatchDatabase)
		}
		testdb.SkipOutsideCI(t, "%s", noDispatchDatabase)
	}
	parsed, err := url.Parse(server)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatalf("the Postgres server's URL (%s) does not parse", dispatchDatabaseURLEnv)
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
