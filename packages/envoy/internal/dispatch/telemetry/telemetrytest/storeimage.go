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

const dispatchDatabaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

const noDispatchDatabase = dispatchDatabaseURLEnv + " is unset, so there is no Postgres to run the test against: " +
	"run bazel test <the test's target>, whose postgres service (services = [\"postgres\"] in its BUILD.bazel) starts one and sets the variable. " +
	"In a Legion pod with legion-testpg on PATH, start the pod's own server (legion-testpg ensure) and set " + dispatchDatabaseURLEnv + " to the URL LEGION_TEST_PG_DSN names."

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
		t.Fatalf("the Postgres server's URL (%s) does not parse", dispatchDatabaseURLEnv)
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
