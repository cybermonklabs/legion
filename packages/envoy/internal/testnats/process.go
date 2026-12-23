//go:build unix

package testnats

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testport/testloopback"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ProcessReady opens the line a Process prints once it serves, which StartProcess and
// StartCalloutHubProcess wait for: what follows it on that line is the process's answer to the
// test that started it, a URL say.
const ProcessReady = "testnats helper process ready: "

var processReadyPrefix = []byte(ProcessReady)

// processRunnerEnv names, where it is set, a program that runs each helper and each command in
// this process's place (StartProcess, HubProcess): `<program> <name> <binary> <its arguments>`,
// with its environment, where name is the helper test, or the command's name with no arguments.
// The program runs it where it chooses, a container with a CPU limit of its own say, hands it the
// program's stdin and hands back its output, forwards its real exit status, and owns cancellation
// and teardown of any remote process or container it started: killing the local runner does not
// by itself prove that a remote process stopped.
const processRunnerEnv = "TESTNATS_PROCESS_RUNNER"

// Process is a program in a process of its own: this test binary run again as one test of its own,
// a helper (StartProcess), or a command a test built (HubProcess). A test runs part of its rig there
// when that part must not share this process's Go scheduler, such as a hub or an authorization
// service beside a reconnect storm's clients.
//
// Stop closes the process's stdin and waits for the owned command to exit and for its output to
// drain; if this process ends without calling Stop, the kernel closes the parent's write end of
// stdin as well. A process that does not stop on stdin EOF, or a runner that does not tear down its
// remote process when its stdin closes or it is killed, can outlive this process.
type Process struct {
	name    string
	program string
	cmd     *exec.Cmd

	stdin   *os.File
	outputR *os.File

	output     *processOutput
	outputDone chan struct{}

	// reaped closes once the sole reaper goroutine's cmd.Wait returns; waitErr is written before
	// that close and read only after reaped closes.
	reaped  chan struct{}
	waitErr error

	// shutdownOnce owns closing stdin, waiting/killing, and joining the reaper and output reader so
	// failed startup, Stop, overlapping Stop calls and t.Cleanup share one shutdown completion.
	shutdownOnce sync.Once
	shutdownErr  error
}

// processOutput captures every byte a Process writes, a last line with no trailing newline
// included, in its logCapture, which String reads while the process still writes, and signals the
// first ProcessReady line on ready.
// Its one writer is startProcess's output reader, so partial and readySent are that writer's
// alone; the capture's own mutex guards the bytes, and nothing holds it while waiting for process
// exit.
type processOutput struct {
	logCapture
	// partial is the line read for ProcessReady since the last newline; nil once ready is sent.
	partial   []byte
	ready     chan string
	readySent bool
}

func newProcessOutput() *processOutput {
	return &processOutput{ready: make(chan string, 1)}
}

// Write appends all bytes of p to the captured output, then checks each line they complete for
// ProcessReady, so a caller woken by ready can read that line through String.
func (o *processOutput) Write(p []byte) (int, error) {
	n, err := o.logCapture.Write(p)
	if !o.readySent {
		rest := p[:n]
		for {
			line, after, complete := bytes.Cut(rest, []byte{'\n'})
			o.partial = append(o.partial, line...)
			if !complete {
				break
			}
			o.deliverReady(o.partial)
			if o.readySent {
				o.partial = nil
				break
			}
			o.partial, rest = o.partial[:0], after
		}
	}
	return n, err
}

func (o *processOutput) deliverReady(line []byte) {
	answer, ok := bytes.CutPrefix(line, processReadyPrefix)
	if !ok {
		return
	}
	o.readySent = true
	o.ready <- string(answer)
}

// helperTimeoutArg formats an explicit -test.timeout for the helper process from t's remaining
// deadline, or explicit 0 when the parent test has no deadline, so the helper never falls back to
// Go's unrelated ten-minute default.
func helperTimeoutArg(t testing.TB) string {
	if timed, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		if deadline, bounded := timed.Deadline(); bounded {
			remaining := max(time.Until(deadline), time.Millisecond)
			return "-test.timeout=" + remaining.String()
		}
	}
	return "-test.timeout=0"
}

// cleanupBound returns a bounded deadline inside the reserved cleanup share for post-deadline reap
// and output-reader joins so cleanup work never runs unboundedly or past go test's alarm.
func cleanupBound(t testing.TB) waitEnd {
	share := testwait.CleanupShare
	if timed, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		if deadline, bounded := timed.Deadline(); bounded {
			remaining := time.Until(deadline)
			share = min(share, max(remaining/3, 100*time.Millisecond))
		}
	}
	return waitEnd{end: time.Now().Add(share), bounded: true}
}

// StartProcess runs helper, a test of binary, as a Process (startProcess). binary is the test
// binary itself, os.Args[0] in its caller's test file, so that a test that starts itself names it
// there. env must carry the variable the helper checks first, so that the helper runs only as a
// Process.
func StartProcess(t testing.TB, binary, helper string, env ...string) (*Process, string) {
	t.Helper()
	return startProcess(t, helper, binary, []string{"-test.run=^" + helper + "$", "-test.count=1", "-test.v", helperTimeoutArg(t)}, env)
}

// startProcess runs binary with args, through the runner processRunnerEnv names where it is set,
// alone in a process of its own, the Process named name, with env added to this process's
// environment, and returns once that process prints its ProcessReady line, with what follows it on
// that line. A process that ends before that line, or that has not printed it by the end of a wait
// on a server's own fact (boundOf), fails the test naming it and all it printed.
func startProcess(t testing.TB, name, binary string, args, env []string) (*Process, string) {
	t.Helper()
	program := binary
	if runner := os.Getenv(processRunnerEnv); runner != "" {
		program, args = runner, append([]string{name, binary}, args...)
	}

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatalf("the process %s: create stdin pipe: %v", name, err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		t.Fatalf("the process %s: create output pipe: %v", name, err)
	}

	cmd := exec.Command(program, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = inR
	cmd.Stdout = outW
	cmd.Stderr = outW
	if err := cmd.Start(); err != nil {
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
		t.Fatalf("start the process %s: %v", name, err)
	}
	// Close the parent's copies of the child-owned ends immediately after Start so EOF is observed
	// once the process (and any descendant inheriting the pipe) closes them.
	_ = inR.Close()
	_ = outW.Close()

	p := &Process{
		name:       name,
		program:    program,
		cmd:        cmd,
		stdin:      inW,
		outputR:    outR,
		output:     newProcessOutput(),
		outputDone: make(chan struct{}),
		reaped:     make(chan struct{}),
	}
	// One sole reaper calls cmd.Wait independently of output completion.
	go func() {
		p.waitErr = p.cmd.Wait()
		close(p.reaped)
	}()
	// One output reader drains every byte of the combined stdout/stderr pipe.
	go func() {
		defer close(p.outputDone)
		_, _ = io.Copy(p.output, outR)
	}()
	t.Cleanup(func() { p.Stop(t) })

	bound := boundOf(t)
	var deadline <-chan time.Time
	if bound.bounded {
		timer := time.NewTimer(time.Until(bound.end))
		defer timer.Stop()
		deadline = timer.C
	}
	var reason string
	select {
	case answer := <-p.output.ready:
		return p, answer
	case <-p.reaped:
		// Give the reader a bounded chance to finish draining any ready line buffered before exit.
		_ = receivedBy(p.outputDone, bound)
		reason = "ended before it was ready"
	case <-p.outputDone:
		reason = "closed its output before it was ready"
	case <-deadline:
		reason = fmt.Sprintf("was not ready by %s, short of the test's deadline", bound)
	}
	// Check readiness once more so an arrival simultaneous with exit, output close, or deadline
	// expiry is taken.
	select {
	case answer := <-p.output.ready:
		return p, answer
	default:
	}
	_, shutdownErr := p.shutdown(t, bound)
	t.Fatalf("the process %s (pid %d) %s (%v); it printed:\n%s", name, p.cmd.Process.Pid, reason, shutdownErr, p.output.String())
	return nil, ""
}

// receivedBy reports whether ch closes by bound, checking ch once more beside deadline expiry so a
// completion simultaneous with the timer is taken. With no deadline it waits until ch closes.
func receivedBy(ch <-chan struct{}, bound waitEnd) bool {
	if !bound.bounded {
		<-ch
		return true
	}
	timer := time.NewTimer(max(time.Until(bound.end), 0))
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// shutdown executes the single shutdown sequence once and shares its completion across failed
// startup, Stop, overlapping Stop calls and t.Cleanup. It returns whether this call ran shutdown
// and the shutdown error.
func (p *Process) shutdown(t testing.TB, bound waitEnd) (bool, error) {
	owned := false
	p.shutdownOnce.Do(func() {
		owned = true
		p.shutdownErr = p.finish(t, bound)
	})
	return owned, p.shutdownErr
}

func (p *Process) finish(t testing.TB, bound waitEnd) error {
	_ = p.stdin.Close()
	if receivedBy(p.reaped, bound) {
		if receivedBy(p.outputDone, bound) {
			_ = p.outputR.Close()
			return p.waitErr
		}
		// The process exited, but something (such as an inherited descendant) kept the output pipe
		// write end open past bound. Force-close the read end to release the reader within the
		// reserved cleanup share; forced output closure is always a named failure.
		_ = p.outputR.Close()
		drained := receivedBy(p.outputDone, cleanupBound(t))
		var problems []string
		if p.waitErr != nil {
			problems = append(problems, fmt.Sprintf("exited with %v", p.waitErr))
		} else {
			problems = append(problems, "exited")
		}
		if drained {
			problems = append(problems, fmt.Sprintf("its output stayed open past %s and was forcibly closed", bound))
		} else {
			problems = append(problems, fmt.Sprintf("its output stayed open past %s, was forcibly closed, and its reader did not stop within cleanup", bound))
		}
		return errors.New(strings.Join(problems, "; "))
	}

	// The owned command did not exit by bound: kill only the owned command, bound the remaining
	// reap, and close the owned output read end so the reader cannot block on an inherited writer.
	killErr := p.cmd.Process.Kill()
	reaped := receivedBy(p.reaped, cleanupBound(t))
	_ = p.outputR.Close()
	drained := receivedBy(p.outputDone, cleanupBound(t))

	var problems []string
	if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
		problems = append(problems, fmt.Sprintf("had not exited by %s, short of the test's deadline, and killing it failed (%v)", bound, killErr))
	} else {
		problems = append(problems, fmt.Sprintf("had not exited by %s, short of the test's deadline, and was killed", bound))
	}
	if reaped {
		if p.waitErr != nil {
			problems = append(problems, fmt.Sprintf("reaped (%v)", p.waitErr))
		} else {
			problems = append(problems, "reaped")
		}
	} else {
		problems = append(problems, fmt.Sprintf("was not reaped within cleanup (program %q, pid %d)", p.program, p.cmd.Process.Pid))
	}
	if !drained {
		problems = append(problems, "its output reader did not stop after forced closure within cleanup")
	}
	return errors.New(strings.Join(problems, "; "))
}

// Stop closes the process's stdin, which asks it to exit, and returns once it has been reaped and
// its output has drained. A process that fails, whose output must be forcibly closed, or that has
// not exited by the end of a wait on a server's own fact (boundOf) fails the test naming it.
// Overlapping or repeated Stop calls wait for the shared shutdown completion without reporting
// twice.
func (p *Process) Stop(t testing.TB) {
	t.Helper()
	owned, err := p.shutdown(t, boundOf(t))
	if !owned || err == nil {
		return
	}
	t.Errorf("the process %s (pid %d) failed to stop cleanly (%v); it printed:\n%s", p.name, p.cmd.Process.Pid, err, p.output.String())
}

// AwaitStop returns once the test that started this process (StartProcess,
// StartCalloutHubProcess) stops it, or ends.
func AwaitStop() { _, _ = io.Copy(io.Discard, os.Stdin) }

// hubProcessEnv names, in a hub process's environment, the directory of the hub it serves: the
// configuration (nats.conf), the client address (address) and the JetStream store (ServeHub).
const hubProcessEnv = "TESTNATS_HUB_PROCESS_DIR"

// HubProcess is a nats-server in a process of its own (Process), served by the hubprocess command
// (cmd/hubprocess, ServeHub). Its client URL stays the same across every Restart; each start gives
// it a new monitoring port, which MonitorURL reads.
//
// The command is a build of its own so that a race-detector test binary does not serve its hub:
// under the race detector the server takes several times as long over each message, and it reads
// all of an auth service's answers from that service's one connection, one after another, so a
// reconnect storm's answers wait in it past its authorization timeout. A deployed hub is a plain
// build.
type HubProcess struct {
	binary string
	dir    string
	url    string

	mu      sync.Mutex
	process *Process
	monitor string
}

// StartCalloutHubProcess is StartWithCalloutServer with the server in a process of its own, served
// by binary, a build of the hubprocess command with no race detector (HubProcess says why), which
// a test gets from cmdtest.BuildCommand: it returns the hub and its client URL once the hub admits
// the service's own user.
func StartCalloutHubProcess(t testing.TB, binary string, keys CalloutKeys, static ...StaticUser) (*HubProcess, string) {
	t.Helper()
	ip := testloopback.LoopbackIP()
	reservation, port, err := testloopback.Reserve(&syscall.SockaddrInet4{Addr: [4]byte(ip)})
	if err != nil {
		t.Fatalf("reserve the hub process's address: %v", err)
	}
	// Register reservation cleanup before launching any child process so LIFO cleanup stops the
	// last child before releasing the reserved port.
	t.Cleanup(func() { _ = syscall.Close(reservation) })
	address := net.JoinHostPort(ip.String(), strconv.Itoa(port))
	h := &HubProcess{
		binary: binary,
		dir:    t.TempDir(),
		url:    "nats://" + address,
	}
	if err := os.WriteFile(filepath.Join(h.dir, "address"), []byte(address), 0o600); err != nil {
		t.Fatalf("write the hub process's address: %v", err)
	}
	h.launch(t, CalloutConfig(keys, static...))
	awaitSeed(t, h.url, keys.ServiceSeed)
	return h, h.url
}

// MonitorURL is the monitoring endpoint of the hub's current process, where /varz and /connz are.
func (h *HubProcess) MonitorURL() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.monitor
}

// Restart stops the hub's process and starts a new one on config, at the same client address and
// on the same store, as an operator restarts a hub: every client and service connected to it is
// dropped, reconnects to the same URL and sends its subscriptions again.
func (h *HubProcess) Restart(t testing.TB, config string) {
	t.Helper()
	h.mu.Lock()
	process := h.process
	h.process, h.monitor = nil, ""
	h.mu.Unlock()
	process.Stop(t)
	h.launch(t, config)
}

func (h *HubProcess) launch(t testing.TB, config string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, "nats.conf"), []byte(config), 0o600); err != nil {
		t.Fatalf("write the hub process's configuration: %v", err)
	}
	process, monitor := startProcess(t, filepath.Base(h.binary), h.binary, nil, []string{hubProcessEnv + "=" + h.dir})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.process, h.monitor = process, monitor
}

// hubReadyProbe is the span ServeHub gives each ask of the hub's own readiness
// (ReadyForConnections). ServeHub runs in the hubprocess command, with no test whose wait could
// pace its asks as awaitReady's does with readyProbe, so this span paces them: over 25 ms,
// nats-server checks its listeners every 25 ms within it rather than at once again, and ServeHub
// reads the hub's log for a fatal error between asks.
const hubReadyProbe = 100 * time.Millisecond

// ServeHub serves the hub of a HubProcess in the hubprocess command's process, from the directory
// hubProcessEnv names: it prints ProcessReady and the hub's monitoring URL once the hub accepts
// connections, serves until the test that started it stops it (AwaitStop), and then shuts the hub
// down. A hub that logs a fatal error ends it, with that log. Its wait for the hub to accept
// connections has no end of its own: the test's wait for the ready line (startProcess) has one,
// and stops the process at it. Unlike start's servers, it listens on the hub's own client address
// with no relay. It is never reloaded, so the race outliveResponseTimers keeps a reloaded server
// from does not arise in it.
func ServeHub() error {
	dir := os.Getenv(hubProcessEnv)
	if dir == "" {
		return fmt.Errorf("%s names no hub directory", hubProcessEnv)
	}
	address, err := os.ReadFile(filepath.Join(dir, "address"))
	if err != nil {
		return fmt.Errorf("read the hub's address: %w", err)
	}
	host, port, err := net.SplitHostPort(string(address))
	if err != nil {
		return fmt.Errorf("the hub's address %q: %w", address, err)
	}
	opts, err := serverOptions(filepath.Join(dir, "nats.conf"), []string{"-js"}, filepath.Join(dir, "store"), host, nil)
	if err != nil {
		return fmt.Errorf("read the hub's configuration: %w", err)
	}
	if opts.Port, err = strconv.Atoi(port); err != nil {
		return fmt.Errorf("the hub's port %q: %w", port, err)
	}
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		return fmt.Errorf("create the hub: %w", err)
	}
	log := &logCapture{}
	srv.SetLoggerV2(log, opts.Debug, opts.Trace, false)
	defer func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	go srv.Start()
	for ready := false; !ready; {
		ready = srv.ReadyForConnections(hubReadyProbe)
		if log.fatalLogged() {
			return fmt.Errorf("the hub did not accept connections: it logged a fatal error: %s", log.String())
		}
	}
	monitor := srv.MonitorAddr()
	if monitor == nil {
		return errors.New("the hub has no monitoring listener")
	}
	fmt.Println(ProcessReady + "http://" + monitor.String())
	AwaitStop()
	return nil
}
