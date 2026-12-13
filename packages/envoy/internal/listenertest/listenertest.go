// Package listenertest is what a test of the Envoy listener process takes rather than copies: the
// listener's test build (Binary), its start on a port the test holds (Start), a session's stand-in
// that answers each relay frame by a rule the test gives (StartStandIn), a client of the
// observation build's control server (Control), which holds the listener at its named barriers and
// reads its ordered stream of events, and the reads, holds and stops of a listener's stream census
// that the census's process tests share (census.go). It is an ordinary package rather than a
// _test.go file because cmd/listener is package main, whose test helpers no other package can
// import, and the tests of cmd/listener, of cmd/dispatch and of the programs beside it (the probe)
// start the same listener.
//
// Tests without a listener use OpenCIStore, OpenRoleRegistry and OpenSessionRegistry so their
// buckets carry the same configuration as the listener's.
//
// A package whose tests call Binary or Start runs them through cmdtest.Main (or cmdtest.Run), which
// makes and removes the directory the binary is built into.
package listenertest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// ObservationTag is the build tag of the listener's observation build: a listener built with it
// serves the control server ENVOY_OBSERVATION_ADDR names, and every other build refuses that
// setting at its start.
const ObservationTag = "envoy_observation_test"

// Build is one build of the listener: Tags its build tags (ObservationTag for the observation
// build), and X the linker's -X assignments, each name=value with the name as -X takes it
// (main.storeRequestWaitBuild=150s, or a package's import path and variable).
type Build struct {
	Tags []string
	X    []string
}

// Binary is the listener's binary of build, built from cmd/listener once per test process and
// shared by every test of that process that asks for the same build (cmdtest.BuildCommand).
func Binary(t testing.TB, build Build) string {
	t.Helper()
	var flags []string
	if len(build.Tags) > 0 {
		flags = append(flags, "-tags", strings.Join(build.Tags, ","))
	}
	if len(build.X) > 0 {
		assignments := make([]string, 0, 2*len(build.X))
		for _, x := range build.X {
			assignments = append(assignments, "-X", x)
		}
		flags = append(flags, "-ldflags", strings.Join(assignments, " "))
	}
	dir, err := listenerDir()
	if err != nil {
		t.Fatalf("listenertest: find cmd/listener: %v", err)
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: dir, Flags: flags})
}

// listenerDir is the checkout's cmd/listener, found from this file's own path: under go test
// runtime.Caller names the source on disk, and under Bazel it names the file from the workspace
// root, whose checkout is the directory of the .bazelrc the runfiles link to (testcheckout).
func listenerDir() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("this test binary carries no path for listenertest.go")
	}
	if !filepath.IsAbs(file) {
		pins, err := filepath.EvalSymlinks(testcheckout.Runfile(".bazelrc"))
		if err != nil {
			return "", fmt.Errorf("find the checkout the runfiles link to: %w", err)
		}
		file = filepath.Join(filepath.Dir(pins), file)
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "cmd", "listener"), nil
}

// Options is how Start starts a listener.
type Options struct {
	// Binary is the listener's binary (Binary); empty is the ordinary build's.
	Binary string
	// NATSURL is the hub the listener connects to (NATS_URLS), and MachineID its machine id
	// (ENVOY_MACHINE_ID).
	NATSURL   string
	MachineID string
	// Token is the shared /v1 bearer (ENVOY_API_TOKEN); empty sets none.
	Token string
	// PublicURL names the listener's own origin, URL below, as ENVOY_PUBLIC_URL, once the port the
	// test holds is known: the origin a listener that takes broker access tokens checks each DPoP
	// proof's target against (cmd/listener's EnvPublicURL), so a client that signs its proofs for
	// the URL it calls is admitted. The listener refuses to start with it unless Env names the
	// broker and the listener's own account too.
	PublicURL bool
	// Env is added to the listener's environment after the settings above, so a setting named
	// again there takes the later value.
	Env []string
	// Observe serves the observation build's control server on a loopback address of the
	// listener's choosing (ENVOY_OBSERVATION_ADDR) and hands the listener's Control a client of it;
	// the binary must be of the observation build. Holds names process barriers held from the start
	// (ENVOY_OBSERVATION_HOLD), each until the test releases it through Control.
	Observe bool
	Holds   []string
	// OwnProcessGroup starts the listener in a process group of its own, so a test can stop it with
	// SIGSTOP and resume it without the stop reaching the test's own process group: a kernel that
	// hangs up an orphaned process group holding a stopped process (gVisor does) would otherwise end
	// the test with it.
	OwnProcessGroup bool
	// Stdin is the listener's standard input; nil is the null device. A test build that reads
	// commands there, as the census records' holds do, is given the read end of an os.Pipe, which
	// the test closes once Start returns and writes its commands to the other end.
	Stdin *os.File
}

// Listener is a listener process a test started, serving /v1 on the loopback port Port of URL.
// Its standard output and error are both in Output, the listener's log: Output.Lines reads the
// lines that hold a phrase. The test signals it (Signal, Terminate) and waits for its exit
// (WaitExit, Exited); it is killed when the test ends if it still runs.
type Listener struct {
	*cmdtest.Process
	Port int
	URL  string
	// Control is the client of the observation build's control server, nil unless Options.Observe.
	Control *Control
	// token is the shared /v1 bearer Options.Token, which Call names.
	token string
}

// Start starts a listener as options say, on a loopback port the test holds from that moment,
// which the process inherits as ENVOY_LISTEN_FD and serves on, so no other program can take the
// port before it serves; PORT names the same port, which the listener checks against the socket.
// With Options.Observe it waits for the line that names the control server's address, and fails
// the test when the listener exits first.
func Start(t testing.TB, options Options) *Listener {
	t.Helper()
	binary := options.Binary
	if binary == "" {
		binary = Binary(t, Build{})
	}
	held := cmdtest.HoldPort(t)
	url := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + options.MachineID,
		"NATS_URLS=" + options.NATSURL,
	}
	if options.Token != "" {
		cmd.Env = append(cmd.Env, "ENVOY_API_TOKEN="+options.Token)
	}
	if options.PublicURL {
		cmd.Env = append(cmd.Env, "ENVOY_PUBLIC_URL="+url)
	}
	if options.Observe {
		cmd.Env = append(cmd.Env, "ENVOY_OBSERVATION_ADDR="+testport.LoopbackIP().String()+":0")
	}
	if len(options.Holds) > 0 {
		cmd.Env = append(cmd.Env, "ENVOY_OBSERVATION_HOLD="+strings.Join(options.Holds, ","))
	}
	cmd.Env = append(cmd.Env, options.Env...)
	if options.OwnProcessGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	if options.Stdin != nil {
		cmd.Stdin = options.Stdin
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := &Listener{
		Process: cmdtest.Start(t, "the listener "+options.MachineID, cmd),
		Port:    held.Port,
		URL:     url,
		token:   options.Token,
	}
	if options.Observe {
		listener.Control = NewControl(t, controlAddr(t, listener.Process))
	}
	return listener
}

// controlListeningLine is the message of the observation build's log line naming its control
// server's bound address in its addr field (cmd/listener's observationListeningLine).
const controlListeningLine = "observation control listening"

// controlAddr waits for process to log the control server's address and returns it.
func controlAddr(t testing.TB, process *cmdtest.Process) string {
	t.Helper()
	process.WaitForOutput(t, `"msg":"`+controlListeningLine+`"`)
	for line := range strings.Lines(process.Output.Lines(controlListeningLine)) {
		var record struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == controlListeningLine && record.Addr != "" {
			return record.Addr
		}
	}
	t.Fatalf("listenertest: the listener's output has no JSON line naming its control server's address:\n%s", process.Output.String())
	return ""
}

// Signal sends the listener sig.
func (l *Listener) Signal(t testing.TB, sig syscall.Signal) {
	t.Helper()
	if err := l.Cmd.Process.Signal(sig); err != nil {
		t.Fatalf("listenertest: signal the listener %s: %v", sig, err)
	}
}

// ExitCode is the listener's exit code, and whether it has exited.
func (l *Listener) ExitCode() (int, bool) {
	select {
	case <-l.Process.Exited:
		return l.Cmd.ProcessState.ExitCode(), true
	default:
		return 0, false
	}
}

// OpenCIStore opens the listener's CI store and stops its watcher when the test ends.
func OpenCIStore(t testing.TB, conn *natsgo.Conn, opts ...cistore.Option) *cistore.Store {
	t.Helper()
	opened, err := cistore.Open(testwait.Context(t), conn, logging.New("listener"), opts...)
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

// OpenRoleRegistry opens the listener's interest and role claim buckets and stops their watchers
// when the test ends.
func OpenRoleRegistry(t testing.TB, conn *natsgo.Conn) *store.Registry {
	t.Helper()
	opened, err := store.Open(testwait.Context(t), conn)
	if err != nil {
		t.Fatalf("open the listener's role registry: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

// OpenSessionRegistry opens the listener's session registry and stops its watcher when the test
// ends.
func OpenSessionRegistry(t testing.TB, conn *natsgo.Conn, opts ...session.SessionRegistryOption) *session.SessionRegistry {
	t.Helper()
	opened, err := session.OpenSessionRegistry(testwait.Context(t), conn, opts...)
	if err != nil {
		t.Fatalf("open the listener's session registry: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}
