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
		t.Fatalf("the Postgres server's URL (%s, or the image helper's) does not parse", dispatchDatabaseURLEnv)
	}
	parsed.Path = "/postgres"
	return testdb.WithConnectDeadline(t, testdb.DatabaseOn(t, parsed.String(), "", "eventstore"))
}

const imageHelperEnv = "TELEMETRY_STORE_IMAGE_HELPER"

var imageHelper struct {
	mu      sync.Mutex
	started bool
	cmd     *exec.Cmd
	client  *rpc.Client
	err     error
}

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

func imageHelperClient() (*rpc.Client, error) {
	imageHelper.mu.Lock()
	defer imageHelper.mu.Unlock()
	if !imageHelper.started {
		imageHelper.started = true
		imageHelper.cmd, imageHelper.client, imageHelper.err = startImageHelper()
	}
	return imageHelper.client, imageHelper.err
}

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

type helperPipes struct {
	io.Reader
	input io.WriteCloser
}

func (p helperPipes) Write(b []byte) (int, error) { return p.input.Write(b) }
func (p helperPipes) Close() error                { return p.input.Close() }
