package launchercmd

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/dispatchlauncher"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func TestMain(m *testing.M) {
	if os.Getenv("LAUNCHER_TEST_PROGRAM") != "1" {
		os.Exit(m.Run())
	}
	stdio := dispatchcli.Stdio{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	os.Exit(dispatchcli.Main(os.Args[1:], os.Getenv, stdio, nil, frameGroup(testFrame{}, MigrationRows())))
}

func frameGroup(frame testFrame, rows []clikit.MigrationRow) dispatchcli.AddGroup {
	return func(r dispatchcli.Registrar) {
		r.Migrate(rows...)
		Add(r.Program(), r.Root(), frame)
	}
}

func testProgram(frame testFrame) *clikit.Program {
	root := &cobra.Command{Use: "dispatch", Short: "Coordinate work in Dispatch"}
	p := &clikit.Program{Root: root, Version: "test", Settings: &clikit.Settings{}, HeldRights: func() ([]clikit.Right, bool) { return nil, false }}
	p.Migration = MigrationRows()
	Add(p, root, frame)
	return p
}

type testFrame struct{}

func forbidFrameRead() {
	if os.Getenv("TEST_NO_FRAME_READS") == "1" {
		panic("command called the frame during help or argument parsing")
	}
}

func (testFrame) Getenv(name string) string { forbidFrameRead(); return os.Getenv(name) }
func (testFrame) DispatchURL() string       { forbidFrameRead(); return os.Getenv("TEST_DISPATCH_URL") }
func (testFrame) DetectedSession(context.Context) (string, error) {
	forbidFrameRead()
	return os.Getenv("TEST_DETECTED_SESSION"), nil
}
func (testFrame) DispatchDoer(session string) dispatchlauncher.Doer {
	forbidFrameRead()
	return testDoer{session}
}
func (testFrame) Clock() dispatchlauncher.Clock { forbidFrameRead(); return testClock{} }
func (testFrame) UserAgent(command string) string {
	forbidFrameRead()
	return "dispatch/test " + command
}
func (testFrame) CheckOperation(_ context.Context, _, method, path string, query ...string) error {
	forbidFrameRead()
	if log := os.Getenv("TEST_OPERATION_LOG"); log != "" {
		file, err := os.OpenFile(log, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(file, "%s %s %v\n", method, path, query)
		_ = file.Close()
		if err != nil {
			return err
		}
	}
	if os.Getenv("TEST_MISSING_OPERATION") == path {
		return clikit.Failure(clikit.Problem{Code: clikit.CodeServerLacksOperation, Detail: method + " " + path})
	}
	return nil
}
func (testFrame) ReadFile(path string, limit int64) ([]byte, error) {
	forbidFrameRead()
	if path == "-" {
		return io.ReadAll(io.LimitReader(os.Stdin, limit+1))
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit+1))
}

type testClock struct{}

func (testClock) Now() time.Time { return time.Unix(0, 0).UTC() }
func (testClock) After(d time.Duration) <-chan time.Time {
	if d <= time.Second {
		d /= 1000
	}
	return time.After(d)
}

type testDoer struct{ session string }

func (d testDoer) Do(req *http.Request) (*http.Response, error) {
	session := d.session
	if session == "" {
		session = "caller"
	}
	req.Header.Set("Authorization", "Worker "+session)
	if req.Method == http.MethodPut {
		key := req.Header.Get("Idempotency-Key")
		if _, err := os.Stat(filepath.Join(os.Getenv("WORK"), "saved", key+".json")); err != nil {
			return nil, fmt.Errorf("saved request unavailable at transport entry: %w", err)
		}
	}
	return (&http.Transport{}).RoundTrip(req)
}

func TestLauncherScripts(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob("testdata/script/launcher_*.txtar")
	if err != nil || len(paths) == 0 {
		t.Fatalf("launcher scripts: %v, %v", paths, err)
	}
	clitest.Scripts(t, binary, testscript.Params{
		Files: paths,
		Setup: setupFixture,
		Cmds: map[string]func(*testscript.TestScript, bool, []string){
			"dispatch-exit":    dispatchExit,
			"fixture-counts":   fixtureCounts,
			"fixture-mode":     fixtureMode,
			"fixture-requests": fixtureRequests,
			"fixture-saved":    fixtureSaved,
			"fixture-sized":    fixtureSized,
		},
	})
}

func dispatchExit(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("use dispatch-exit STATUS ARGS...")
	}
	want, err := strconv.Atoi(args[0])
	ts.Check(err)
	err = ts.Exec(ts.Getenv("CLI_BINARY"), args[1:]...)
	got := 0
	if err != nil {
		status, ok := err.(*exec.ExitError)
		if !ok {
			ts.Fatalf("execute dispatch: %v", err)
		}
		got = status.ExitCode()
	}
	if got != want {
		ts.Fatalf("dispatch %v exited %d, want %d", args[1:], got, want)
	}
}
