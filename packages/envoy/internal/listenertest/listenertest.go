package listenertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire"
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
	dir, err := listenerDir()
	if err != nil {
		t.Fatalf("listenertest: find cmd/listener: %v", err)
	}
	c := build.command()
	c.Dir = dir
	return cmdtest.BuildCommand(t, c)
}

// NextBinary is the binary of build that replaces Binary's in an upgrade (cmdtest.NextRelease).
func NextBinary(t testing.TB, build Build) string {
	t.Helper()
	return cmdtest.NextRelease(t, Binary(t, build), build.command(), "cmd/listener")
}

func (build Build) command() cmdtest.Command {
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
	return cmdtest.Command{Name: "envoy-listener", Flags: flags}
}

func listenerDir() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("this test binary carries no path for listenertest.go")
	}
	if !filepath.IsAbs(file) {
		pins, err := filepath.EvalSymlinks(testcheckout.Runfile(".bazelversion"))
		if err != nil {
			return "", fmt.Errorf("find the checkout the runfiles link to: %w", err)
		}
		file = filepath.Join(filepath.Dir(pins), file)
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "cmd", "listener"), nil
}

// Options is how Start starts a listener.
type Options struct {
	Binary        string
	NATSURL       string
	MachineID     string
	Token         string
	PublicURL     bool
	Env           []string
	Observe       bool
	Holds         []string
	Unprovisioned bool
}

// Listener is a listener process a test started, serving /v1 on the loopback port Port of URL.
// Its standard output and error are both in Output, the listener's log: Output.Lines reads the
// lines that hold a phrase. The test signals it (Signal, Terminate) and waits for its exit
// (WaitExit, Exited); it is killed when the test ends if it still runs.
type Listener struct {
	*cmdtest.Process
	Port    int
	URL     string
	Control *Control
}

// Start starts a listener as options say, on a loopback port the test holds from that moment,
// which the process inherits as ENVOY_LISTEN_FD and serves on, so no other program can take the
// port before it serves; PORT names the same port, which the listener checks against the socket.
// It provisions the server first (Provision) unless Options.Unprovisioned. With Options.Observe it
// waits for the line that names the control server's address, and fails the test when the listener
// exits first.
func Start(t testing.TB, options Options) *Listener {
	t.Helper()
	binary := options.Binary
	if binary == "" {
		binary = Binary(t, Build{})
	}
	if !options.Unprovisioned {
		Provision(t, options.NATSURL, options.Env)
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
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := &Listener{
		Process: cmdtest.Start(t, "the listener "+options.MachineID, cmd),
		Port:    held.Port,
		URL:     url,
	}
	if options.Observe {
		listener.Control = NewControl(t, controlAddr(t, listener.Process))
	}
	return listener
}

const controlListeningLine = "observation control listening"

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

func StoreSend(ctx context.Context, js natsgo.JetStreamContext, send listenerwire.SendRequest) (contracts.Envelope, *natsgo.PubAck, error) {
	item := contracts.AgentSendEnvelope(send.TargetSession, send.IdempotencyKey, contracts.Message{
		Source: send.Source, SourceSession: send.SourceSession, Text: send.Message, Payload: send.Payload,
	})
	data, err := json.Marshal(item)
	if err != nil {
		return item, nil, err
	}
	ack, err := js.Publish(item.Topic, data, natsgo.MsgId(bus.ForwardMsgID(item.DedupeKey, item.Topic)), natsgo.Context(ctx))
	return item, ack, err
}
