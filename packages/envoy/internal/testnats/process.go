//go:build unix

package testnats

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ProcessReady = "testnats helper process ready: "

var processReadyPrefix = []byte(ProcessReady)

const processRunnerEnv = "TESTNATS_PROCESS_RUNNER"

type Process struct {
	name    string
	program string
	cmd     *exec.Cmd

	stdin   *os.File
	outputR *os.File

	output     *processOutput
	outputDone chan struct{}

	reaped  chan struct{}
	waitErr error

	shutdownOnce sync.Once
	shutdownErr  error
}

type processOutput struct {
	logCapture
	partial   []byte
	ready     chan string
	readySent bool
}

func newProcessOutput() *processOutput {
	return &processOutput{ready: make(chan string, 1)}
}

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

func helperTimeoutArg(t testing.TB) string {
	if timed, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		if deadline, bounded := timed.Deadline(); bounded {
			remaining := max(time.Until(deadline), time.Millisecond)
			return "-test.timeout=" + remaining.String()
		}
	}
	return "-test.timeout=0"
}

func cleanupBound(t testing.TB) waitEnd {
	share := testwait.CleanupShare()
	if timed, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		if deadline, bounded := timed.Deadline(); bounded {
			remaining := time.Until(deadline)
			share = min(share, max(remaining/3, 100*time.Millisecond))
		}
	}
	return waitEnd{end: time.Now().Add(share), bounded: true}
}

func StartProcess(t testing.TB, binary, helper string, env ...string) (*Process, string) {
	t.Helper()
	return startProcess(t, helper, binary, []string{"-test.run=^" + helper + "$", "-test.count=1", "-test.v", helperTimeoutArg(t)}, env)
}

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
	go func() {
		p.waitErr = p.cmd.Wait()
		close(p.reaped)
	}()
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
		_ = receivedBy(p.outputDone, bound)
		reason = "ended before it was ready"
	case <-p.outputDone:
		reason = "closed its output before it was ready"
	case <-deadline:
		reason = fmt.Sprintf("was not ready by %s, short of the test's deadline", bound)
	}
	select {
	case answer := <-p.output.ready:
		return p, answer
	default:
	}
	_, shutdownErr := p.shutdown(t, bound)
	t.Fatalf("the process %s (pid %d) %s (%v); it printed:\n%s", name, p.cmd.Process.Pid, reason, shutdownErr, p.output.String())
	return nil, ""
}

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

func (p *Process) Stop(t testing.TB) {
	t.Helper()
	owned, err := p.shutdown(t, boundOf(t))
	if !owned || err == nil {
		return
	}
	t.Errorf("the process %s (pid %d) failed to stop cleanly (%v); it printed:\n%s", p.name, p.cmd.Process.Pid, err, p.output.String())
}

func AwaitStop() { _, _ = io.Copy(io.Discard, os.Stdin) }

const hubProcessEnv = "TESTNATS_HUB_PROCESS_DIR"

type HubProcess struct {
	binary string
	dir    string
	url    string

	name, webSocketURL string

	mu      sync.Mutex
	process *Process
	monitor string
}

func newHubProcess(t testing.TB, binary string) *HubProcess {
	t.Helper()
	address := reserveHubAddress(t)
	h := &HubProcess{
		binary: binary,
		dir:    t.TempDir(),
		url:    "nats://" + address,
	}
	if err := os.WriteFile(filepath.Join(h.dir, "address"), []byte(address), 0o600); err != nil {
		t.Fatalf("write the hub process's address: %v", err)
	}
	return h
}

func reserveHubAddress(t testing.TB) string {
	t.Helper()
	ip := testport.LoopbackIP()
	reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte(ip)})
	if err != nil {
		t.Fatalf("reserve the hub process's address: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(reservation) })
	return net.JoinHostPort(ip.String(), strconv.Itoa(port))
}

func StartCalloutHubProcess(t testing.TB, binary string, keys CalloutKeys, static ...StaticUser) (*HubProcess, string) {
	t.Helper()
	h := newHubProcess(t, binary)
	h.launch(t, CalloutConfig(keys, static...))
	awaitSeed(t, h.url, keys.ServiceSeed)
	return h, h.url
}

// StartCalloutHubProcesses starts a hub of three servers, n1 to n3, each a process of its own that also
// takes WebSocket clients. Each server dials those after it, at the address that through makes of the
// one where the other listens for its routes, so a relay there carries every route of n3. A server also
// tells the others of each new route, and they dial the address that it gives: each gives one where
// nothing listens, since a route made that way would pass by the relay. Each also has a route to itself,
// which it drops: JetStream starts in no cluster whose server has none.
func StartCalloutHubProcesses(t testing.TB, binary string, keys CalloutKeys, through func(server, address string) string, static ...StaticUser) HubProcesses {
	t.Helper()
	hubs := make(HubProcesses, 3)
	listens, routes := make([]string, len(hubs)), make([]string, len(hubs))
	for i := range hubs {
		hubs[i] = newHubProcess(t, binary)
		hubs[i].name, hubs[i].webSocketURL = memberName(i), "ws://"+reserveHubAddress(t)
		listens[i] = reserveHubAddress(t)
		routes[i] = fmt.Sprintf("%q", "nats-route://"+through(hubs[i].name, listens[i]))
	}
	for i, h := range hubs {
		h.launch(t, fmt.Sprintf("server_name: %q\ndebug: true\ncluster { name: \"envoy-test\", listen: %q, no_advertise: true, advertise: \"127.0.0.1:1\", routes: [ %s ] }\nwebsocket { listen: %q, no_tls: true }\n%s",
			h.name, listens[i], strings.Join(routes[i:], ", "), strings.TrimPrefix(h.webSocketURL, "ws://"), CalloutConfig(keys, static...)))
	}
	for _, h := range hubs {
		testwait.Eventually(t, h.name+" to have a route to each other server", func() bool { return len(h.RoutedTo(t)) == len(hubs)-1 })
		awaitSeed(t, h.url, keys.ServiceSeed)
	}
	return hubs
}

// HubProcesses is a hub whose servers are processes of their own.
type HubProcesses []*HubProcess

// Size is how many servers the hub has.
func (hubs HubProcesses) Size() int { return len(hubs) }

// AwaitInterest returns once each server passes a message on subject on.
func (hubs HubProcesses) AwaitInterest(t testing.TB, subject string) {
	t.Helper()
	for _, h := range hubs {
		testwait.Eventually(t, h.name+" to hold interest in "+subject, func() bool { return h.holdsInterest(t, subject) })
	}
}

func (h *HubProcess) holdsInterest(t testing.TB, subject string) bool {
	t.Helper()
	var own natsserver.Subsz
	h.readMonitor(t, "/subsz?subs=1&limit=100000", &own)
	if slices.ContainsFunc(own.Subs, func(sub natsserver.SubDetail) bool { return natsserver.SubjectsCollide(sub.Subject, subject) }) {
		return true
	}
	var list natsserver.Routez
	h.readMonitor(t, "/routez?subs=1", &list)
	return slices.ContainsFunc(list.Routes, func(route *natsserver.RouteInfo) bool {
		return slices.ContainsFunc(route.Subs, func(sub string) bool { return natsserver.SubjectsCollide(sub, subject) })
	})
}

func (h *HubProcess) Name() string { return h.name }

func (h *HubProcess) URL() string { return h.url }

func (h *HubProcess) WebSocketURL() string { return h.webSocketURL }

// Log is what the server has logged so far, each line with its clock time.
func (h *HubProcess) Log() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.process.output.String()
}

// RoutedTo answers the names of the servers to which h has a route now.
func (h *HubProcess) RoutedTo(t testing.TB) map[string]bool {
	t.Helper()
	var list natsserver.Routez
	h.readMonitor(t, "/routez", &list)
	names := map[string]bool{}
	for _, route := range list.Routes {
		names[route.RemoteName] = true
	}
	return names
}

// HasClient reports whether a client whose name begins with name is connected to h now.
func (h *HubProcess) HasClient(t testing.TB, name string) bool {
	t.Helper()
	var list natsserver.Connz
	h.readMonitor(t, "/connz", &list)
	return slices.ContainsFunc(list.Conns, func(conn *natsserver.ConnInfo) bool { return strings.HasPrefix(conn.Name, name) })
}

// Closed is the connection cid once h has closed it, as h's monitor keeps it: with the reason h gives and
// the moments it began and ended on h's clock.
func (h *HubProcess) Closed(t testing.TB, cid uint64) *natsserver.ConnInfo {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%s to close the connection %d", h.name, cid), func() (*natsserver.ConnInfo, bool) {
		var list natsserver.Connz
		h.readMonitor(t, fmt.Sprintf("/connz?state=closed&cid=%d", cid), &list)
		if len(list.Conns) != 1 || list.Conns[0].Stop == nil {
			return nil, false
		}
		return list.Conns[0], true
	})
}

func (h *HubProcess) readMonitor(t testing.TB, path string, into any) {
	t.Helper()
	response, err := http.Get(h.MonitorURL() + path)
	if err != nil {
		t.Fatalf("read %s of %s: %v", path, h.name, err)
	}
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(into); err != nil {
		t.Fatalf("read %s of %s: %v", path, h.name, err)
	}
}

// Freeze stops the process where it is, with its connections open, until the caller calls goOn or the
// test ends. It returns once every thread of the process stands still, since one that still runs could
// answer a question that comes right after the signal.
func (h *HubProcess) Freeze(t testing.TB) (goOn func()) {
	t.Helper()
	h.mu.Lock()
	process := h.process.cmd.Process
	h.mu.Unlock()
	if err := process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatalf("stop %s where it is: %v", h.name, err)
	}
	var state syscall.WaitStatus
	_, err := syscall.Wait4(process.Pid, &state, syscall.WUNTRACED, nil)
	for errors.Is(err, syscall.EINTR) {
		_, err = syscall.Wait4(process.Pid, &state, syscall.WUNTRACED, nil)
	}
	if err != nil || !state.Stopped() {
		t.Fatalf("%s does not stand still: status %#x, %v", h.name, uint32(state), err)
	}
	goOn = sync.OnceFunc(func() {
		if err := process.Signal(syscall.SIGCONT); err != nil {
			t.Errorf("have %s go on: %v", h.name, err)
		}
	})
	t.Cleanup(goOn)
	return goOn
}

func (h *HubProcess) MonitorURL() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.monitor
}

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

const hubReadyProbe = 100 * time.Millisecond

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
	opts, err := serverOptions(filepath.Join(dir, "nats.conf"), []string{"-js"}, filepath.Join(dir, "store"), host)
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
	log := &logCapture{also: os.Stderr}
	srv.SetLoggerV2(log, opts.Debug, opts.Trace, false)
	returned := make(chan struct{})
	defer func() {
		<-returned
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	go func() {
		defer close(returned)
		srv.Start()
	}()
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
