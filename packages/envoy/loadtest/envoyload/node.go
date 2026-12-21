package envoyload

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Defaults of a NodeSupervisor and of `loadgen envoy-node` and `loadgen envoy-replica`.
const (
	DefaultNodeGrace = 20 * time.Second
	defaultCgroupDir = "/sys/fs/cgroup"
	defaultProcRoot  = "/proc"
)

// errNodeNotRunning is a signal asked of a server that is not running.
var errNodeNotRunning = errors.New("the server is not running")

// NodeSupervisor supervises one server process of the cluster, or one program of a replica: it
// starts, kills, stops, continues, reloads, restarts and shuts it down, switches a replica's
// fanoutproto decision trace, and reads its container's cgroup and its /proc files. Args is the
// process's command line, empty for the route-proxies container's supervisor, which runs proxies
// and no process (RunProxiesCommand); EnvFile, where set, is a JSON object of the settings each
// start adds to the supervisor's own environment; Grace is how long Shutdown waits after SIGTERM
// before SIGKILL (DefaultNodeGrace where 0); CgroupDir and ProcRoot are /sys/fs/cgroup and /proc
// where empty. ProxyFile, where set, names the delay proxies a replica's program dials its NATS
// servers through (replicaProxyConfig), which the first start starts.
type NodeSupervisor struct {
	Args      []string
	EnvFile   string
	Stdout    io.Writer
	Stderr    io.Writer
	Grace     time.Duration
	CgroupDir string
	ProcRoot  string
	ProxyFile string

	mu          sync.Mutex
	proc        *nodeProcess
	plannedDown bool
	proxies     []replicaProxy
}

// replicaProxyConfig is a proxy file: the round trip each proxy adds where its route names none,
// and its routes. Cluster says the proxies relay NATS routes, which speak no client protocol, so
// they read none and keep no request; Record has the proxies keep each request from their start
// (DelayProxy.Record).
type replicaProxyConfig struct {
	RoundTripMS float64             `json:"round_trip_ms"`
	Cluster     bool                `json:"cluster,omitempty"`
	Record      bool                `json:"record,omitempty"`
	Routes      []replicaProxyRoute `json:"routes"`
}

// replicaProxyRoute is one proxy: the address its client dials and the server's, the peer whose
// routes dial a route proxy, and the round trip of its own link, where it has one.
type replicaProxyRoute struct {
	Server      string  `json:"server"`
	From        string  `json:"from,omitempty"`
	Listen      string  `json:"listen"`
	Target      string  `json:"target"`
	RoundTripMS float64 `json:"round_trip_ms,omitempty"`
}

// roundTrip is the round trip the proxy of route adds: its own, else the file's.
func (c replicaProxyConfig) roundTrip(route replicaProxyRoute) time.Duration {
	return time.Duration(cmp.Or(route.RoundTripMS, c.RoundTripMS) * float64(time.Millisecond))
}

// replicaProxy is one running delay proxy and the server it relays to.
type replicaProxy struct {
	server string
	proxy  *DelayProxy
}

// nodeProcess is one start of the server. state and endedAt are set before done closes.
type nodeProcess struct {
	cmd     *exec.Cmd
	done    chan struct{}
	state   *os.ProcessState
	endedAt time.Time
}

// Start starts the server; it refuses while one runs, and where it cannot read EnvFile or start
// the proxies of ProxyFile.
func (s *NodeSupervisor) Start() error {
	if len(s.Args) == 0 {
		return errors.New("node: no server command")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proc != nil && !s.proc.exited() {
		return fmt.Errorf("node: the server runs as pid %d", s.proc.cmd.Process.Pid)
	}
	cmd := exec.Command(s.Args[0], s.Args[1:]...)
	cmd.Stdout, cmd.Stderr = s.Stdout, s.Stderr
	if s.EnvFile != "" {
		env, err := nodeEnv(s.EnvFile)
		if err != nil {
			return err
		}
		cmd.Env = workloadEnv(os.Environ(), env)
	}
	if err := s.startProxiesLocked(); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("node: starting %s: %w", s.Args[0], err)
	}
	p := &nodeProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		p.state, p.endedAt = cmd.ProcessState, time.Now().UTC()
		close(p.done)
	}()
	s.proc, s.plannedDown = p, false
	return nil
}

// nodeEnv is the settings of the environment file path, a JSON object of names and values. Its
// errors never quote the file.
func nodeEnv(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("node: the environment file: %w", err)
	}
	var env map[string]string
	if json.Unmarshal(data, &env) != nil {
		return nil, fmt.Errorf("node: the environment file %s is no JSON object of strings", path)
	}
	return env, nil
}

// startReplicaProxies starts each delay proxy of the proxy file path.
func startReplicaProxies(path string) ([]replicaProxy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("node: the proxy file: %w", err)
	}
	var config replicaProxyConfig
	if err := json.Unmarshal(data, &config); err != nil || config.RoundTripMS < 0 || len(config.Routes) == 0 {
		return nil, fmt.Errorf("node: the proxy file %s names no route or no round trip (%v)", path, err)
	}
	proxies := make([]replicaProxy, 0, len(config.Routes))
	for _, route := range config.Routes {
		start := StartDelayProxy
		if config.Cluster {
			start = startRouteDelayProxy
		}
		proxy, err := start(route.Listen, route.Target, config.roundTrip(route))
		if err != nil {
			for _, started := range proxies {
				_ = started.proxy.Close()
			}
			return nil, fmt.Errorf("node: the delay proxy to %s: %w", route.Server, err)
		}
		if config.Record {
			proxy.Record()
		}
		proxies = append(proxies, replicaProxy{server: route.Server, proxy: proxy})
	}
	return proxies, nil
}

// startProxiesLocked starts the delay proxies of ProxyFile, where it names one, unless they run.
// s.mu is held.
func (s *NodeSupervisor) startProxiesLocked() error {
	if s.ProxyFile == "" || s.proxies != nil {
		return nil
	}
	proxies, err := startReplicaProxies(s.ProxyFile)
	if err != nil {
		return err
	}
	s.proxies = proxies
	return nil
}

// reachTimeout bounds each reach of an address (reachAddress).
const reachTimeout = 10 * time.Second

// reachTarget is one address a reach request names: a NATS server's client or cluster port, its
// route delay proxy (cluster_via_proxy), or its control directory (control).
type reachTarget struct {
	Server  string `json:"server"`
	Port    string `json:"port"`
	Address string `json:"address"`
}

// reachRequest is a reach request's body: whose supervisor it asks, and the targets.
type reachRequest struct {
	From    string        `json:"from"`
	Targets []reachTarget `json:"targets"`
}

// NATSReach is one reach of a NATS server's address: from where (driver, or a replica's instance
// id), the server, its port (client_via_proxy where a replica dialed its delay proxy to the client
// port) and the address dialed, when the reach began, whether the address answered as its port
// does, how long the answer took, and the error where it did not answer.
type NATSReach struct {
	From    string    `json:"from"`
	Server  string    `json:"server"`
	Port    string    `json:"port"`
	Address string    `json:"address"`
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	MS      float64   `json:"ms"`
	Error   string    `json:"error,omitempty"`
}

// reachSeq numbers the status requests a reach writes into a control directory.
var reachSeq atomic.Uint64

// reachAddress reaches address from from and waits, within reachTimeout, for it to answer as port
// does: a client or cluster port, or a route delay proxy, greets with an INFO line, and a control
// directory's supervisor answers a status request. The time runs from the dial or the request to
// the answer.
func reachAddress(ctx context.Context, from, server, port, address string) NATSReach {
	r := NATSReach{From: from, Server: server, Port: port, Address: address, At: time.Now().UTC()}
	ctx, cancel := context.WithTimeout(ctx, reachTimeout)
	defer cancel()
	start := time.Now()
	var err error
	if port == "control" {
		_, err = askControl(ctx, address, fmt.Sprintf("%s-reach-%08d", from, reachSeq.Add(1)), "status", nil)
	} else {
		err = reachGreeting(ctx, address)
	}
	r.MS = float64(time.Since(start)) / float64(time.Millisecond)
	if err != nil {
		r.Error = err.Error()
	} else {
		r.OK = true
	}
	return r
}

// reachGreeting dials address and reads its first line, which a NATS client or cluster port sends
// unasked: INFO and the server's JSON.
func reachGreeting(ctx context.Context, address string) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetReadDeadline(deadline); err != nil {
			return err
		}
	}
	line, err := bufio.NewReader(io.LimitReader(conn, 64<<10)).ReadString('\n')
	if err != nil {
		return fmt.Errorf("no greeting: %w", err)
	}
	if !strings.HasPrefix(line, "INFO ") {
		return fmt.Errorf("greeted with %q, not INFO", strings.TrimSpace(line[:min(len(line), 40)]))
	}
	return nil
}

// askControl writes command, with body after its line, as request tag to the supervisor whose
// control directory is dir, envoy-node or envoy-replica, and answers its answer once it is whole;
// an answer's error is the request's.
func askControl(ctx context.Context, dir, tag, command string, body []byte) (nodeAnswer, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nodeAnswer{}, err
	}
	base := filepath.Join(dir, tag)
	if err := os.WriteFile(base+".next", append([]byte(command+"\n"), body...), 0o600); err != nil {
		return nodeAnswer{}, err
	}
	if err := os.Rename(base+".next", base+".req"); err != nil {
		return nodeAnswer{}, err
	}
	for {
		raw, err := os.ReadFile(base + ".done")
		if err == nil {
			var answer nodeAnswer
			if err := json.Unmarshal(raw, &answer); err != nil {
				return answer, err
			}
			if answer.Command != command {
				return answer, errors.New("load cluster: node answered a different command")
			}
			if answer.Error != "" {
				return answer, errors.New(answer.Error)
			}
			return answer, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nodeAnswer{}, err
		}
		if err := workloadSleep(ctx, 20*time.Millisecond); err != nil {
			return nodeAnswer{}, err
		}
	}
}

// reach reaches each target of body, a reachRequest, and each client target's server through the
// delay proxy ProxyFile names for it, which it starts where no start has yet.
func (s *NodeSupervisor) reach(ctx context.Context, body []byte) ([]NATSReach, error) {
	var request reachRequest
	if err := json.Unmarshal(body, &request); err != nil || len(request.Targets) == 0 {
		return nil, fmt.Errorf("node: the reach request names no target (%v)", err)
	}
	from := cmp.Or(request.From, "supervisor")
	s.mu.Lock()
	err := s.startProxiesLocked()
	proxies := s.proxies
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var reach []NATSReach
	for _, target := range request.Targets {
		if target.Port == "client" {
			for _, p := range proxies {
				if p.server == target.Server {
					reach = append(reach, reachAddress(ctx, from, target.Server, "client_via_proxy", p.proxy.Addr()))
				}
			}
		}
		reach = append(reach, reachAddress(ctx, from, target.Server, target.Port, target.Address))
	}
	return reach, nil
}

// takeRequests is the requests each proxy kept and hands over (DelayProxy.Take), each naming its
// server, in the order they were read.
func (s *NodeSupervisor) takeRequests(all bool) ([]ProxyRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proxies == nil {
		return nil, errors.New("node: no delay proxy runs")
	}
	requests := []ProxyRequest{}
	for _, p := range s.proxies {
		for _, r := range p.proxy.Take(all) {
			r.Server = p.server
			requests = append(requests, r)
		}
	}
	slices.SortStableFunc(requests, func(a, b ProxyRequest) int { return a.ReadAt.Compare(b.ReadAt) })
	return requests, nil
}

// closeProxies closes each delay proxy.
func (s *NodeSupervisor) closeProxies() {
	s.mu.Lock()
	proxies := s.proxies
	s.proxies = nil
	s.mu.Unlock()
	for _, p := range proxies {
		_ = p.proxy.Close()
	}
}

// proxiesSpun is how long proxies have spun in all, in nanoseconds (DelayProxy.Spun), nil where
// there are none.
func proxiesSpun(proxies []replicaProxy) *uint64 {
	if len(proxies) == 0 {
		return nil
	}
	var spun time.Duration
	for _, p := range proxies {
		spun += p.proxy.Spun()
	}
	return new(uint64(spun))
}

// PID is the running server's pid, or 0.
func (s *NodeSupervisor) PID() int {
	if p := s.current(); p != nil && !p.exited() {
		return p.cmd.Process.Pid
	}
	return 0
}

// Running is whether the server's process exists, stopped or not.
func (s *NodeSupervisor) Running() bool { return s.PID() != 0 }

// Stop pauses the server with SIGSTOP.
func (s *NodeSupervisor) Stop() error { return s.signal(syscall.SIGSTOP) }

// Continue resumes a stopped server with SIGCONT.
func (s *NodeSupervisor) Continue() error { return s.signal(syscall.SIGCONT) }

// Reload asks the server to reload its configuration with SIGHUP.
func (s *NodeSupervisor) Reload() error { return s.signal(syscall.SIGHUP) }

// TraceOn turns a replica's fanoutproto decision trace on with SIGUSR1.
func (s *NodeSupervisor) TraceOn() error { return s.signal(syscall.SIGUSR1) }

// TraceOff turns a replica's fanoutproto decision trace off with SIGUSR2.
func (s *NodeSupervisor) TraceOff() error { return s.signal(syscall.SIGUSR2) }

// Kill ends the server with SIGKILL and returns how it ended.
func (s *NodeSupervisor) Kill(ctx context.Context) (*os.ProcessState, error) {
	p := s.current()
	if p == nil || p.exited() {
		return nil, errNodeNotRunning
	}
	if err := p.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		return nil, fmt.Errorf("node: kill: %w", err)
	}
	select {
	case <-p.done:
		s.endPlanned(p)
		return p.state, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Term ends the running server as Shutdown does, and its end is planned, as a kill's is.
func (s *NodeSupervisor) Term(ctx context.Context) (*os.ProcessState, error) {
	p := s.current()
	if p == nil || p.exited() {
		return nil, errNodeNotRunning
	}
	state, err := s.Shutdown(ctx)
	if err != nil {
		return nil, err
	}
	s.endPlanned(p)
	return state, nil
}

// endPlanned marks the end of p, where it is still the current process, as one the driver asked
// for, so that a read of the container after it is no unexpected death.
func (s *NodeSupervisor) endPlanned(p *nodeProcess) {
	s.mu.Lock()
	if s.proc == p {
		s.plannedDown = true
	}
	s.mu.Unlock()
}

// Shutdown ends the server with SIGTERM (and SIGCONT, so a stopped server can act on it), then
// SIGKILL after Grace or when ctx ends, and returns how it ended. It returns the last end of a
// server that is not running, nil where it never ran.
func (s *NodeSupervisor) Shutdown(ctx context.Context) (*os.ProcessState, error) {
	p := s.current()
	if p == nil || p.exited() {
		return p.endState(), nil
	}
	// A process that ended meanwhile answers os.ErrProcessDone, and p.done closes.
	for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGCONT} {
		if err := p.cmd.Process.Signal(sig); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return nil, fmt.Errorf("node: %v: %w", sig, err)
		}
	}
	grace := time.NewTimer(cmp.Or(s.Grace, DefaultNodeGrace))
	defer grace.Stop()
	select {
	case <-p.done:
		return p.state, nil
	case <-grace.C:
	case <-ctx.Done():
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return nil, fmt.Errorf("node: %w", err)
	}
	<-p.done
	return p.state, nil
}

// Restart shuts the running server down, as Shutdown does, and starts it again.
func (s *NodeSupervisor) Restart(ctx context.Context) error {
	if _, err := s.Shutdown(ctx); err != nil {
		return err
	}
	return s.Start()
}

// Wait waits for the server's current process to end and returns how it ended.
func (s *NodeSupervisor) Wait(ctx context.Context) (*os.ProcessState, error) {
	p := s.current()
	if p == nil {
		return nil, errNodeNotRunning
	}
	select {
	case <-p.done:
		return p.state, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ReadCgroup reads the cgroup v2 files of the server's container.
func (s *NodeSupervisor) ReadCgroup() (CgroupSnapshot, error) {
	return ReadCgroupDir(cmp.Or(s.CgroupDir, defaultCgroupDir))
}

// ReadProc reads the running server's /proc files.
func (s *NodeSupervisor) ReadProc() (ProcSnapshot, error) {
	p := s.current()
	if p == nil || p.exited() {
		return ProcSnapshot{}, errNodeNotRunning
	}
	snapshot, err := ReadProcPID(cmp.Or(s.ProcRoot, defaultProcRoot), p.cmd.Process.Pid)
	// Wait may have reaped this generation during the reads. Never use a replacement PID's
	// files, even if the kernel reused it before ReadProcPID finished.
	if p.exited() {
		return ProcSnapshot{}, errNodeNotRunning
	}
	return snapshot, err
}

func (s *NodeSupervisor) current() *nodeProcess {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proc
}

func (s *NodeSupervisor) signal(sig os.Signal) error {
	p := s.current()
	if p == nil || p.exited() {
		return errNodeNotRunning
	}
	if err := p.cmd.Process.Signal(sig); err != nil {
		return fmt.Errorf("node: %v: %w", sig, err)
	}
	return nil
}

func (p *nodeProcess) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *nodeProcess) endState() *os.ProcessState {
	if p == nil {
		return nil
	}
	return p.state
}

// exit is how p ended, nil while it runs.
func (p *nodeProcess) exit() *WaitResult {
	if p == nil || !p.exited() {
		return nil
	}
	r := waitResultOf(p.state, nil)
	r.At = p.endedAt
	return &r
}

// nodeAnswer is the answer to one control request, the <tag>.done file. Exit is how the current
// process ended, where it has; Requests is what a replica's delay proxies kept (take-requests);
// Reach is each reach of a reach request; ProxySpinNS is how long the supervisor's delay proxies
// have spun, in nanoseconds (DelayProxy.Spun), on a read-cgroup of a supervisor that runs any: the
// route-proxies container's, whose route proxies spin, and a replica's, whose client proxies spin
// none.
type nodeAnswer struct {
	Command     string          `json:"command"`
	At          time.Time       `json:"at"`
	PID         int             `json:"pid"`
	Running     bool            `json:"running"`
	PlannedDown bool            `json:"planned_down,omitempty"`
	Ended       string          `json:"ended,omitempty"`
	Exit        *WaitResult     `json:"exit,omitempty"`
	Error       string          `json:"error,omitempty"`
	Cgroup      *CgroupSnapshot `json:"cgroup,omitempty"`
	Proc        *ProcSnapshot   `json:"proc,omitempty"`
	ProxySpinNS *uint64         `json:"proxy_spin_ns,omitempty"`
	Requests    []ProxyRequest  `json:"requests,omitempty"`
	Reach       []NATSReach     `json:"reach,omitempty"`
}

// RunNodeCommand is `loadgen envoy-node`: it supervises one server of the cluster, which shares
// the driver's pod, and serves the driver's requests until a stop-supervisor request, the stop
// file, or SIGTERM. It starts the server at once, and the driver writes a request as
// <control-dir>/<tag>.req holding one command (kill, term, stop, continue, restart, reload,
// read-cgroup, status or stop-supervisor), which the node renames <tag>.taken and answers in
// <tag>.done. It runs no delay proxy: a native run's route proxies run in a container of their own
// (RunProxiesCommand).
func RunNodeCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-node", flag.ContinueOnError)
	name := fs.String("name", "", "the server's name, as nats-0")
	config := fs.String("config", "", "the server's rendered nats.conf")
	natsBin := fs.String("nats-bin", "nats-server", "the nats-server binary")
	controlDir := fs.String("control-dir", "", "the directory of this node's <tag>.req requests and <tag>.done answers")
	stopFile := fs.String("stop-file", "", "a file whose existence ends the node")
	logFile := fs.String("log", "", "the server's log file; empty logs to standard error")
	cgroupDir := fs.String("cgroup-dir", defaultCgroupDir, "the container's cgroup v2 directory")
	procRoot := fs.String("proc-root", defaultProcRoot, "the proc file system")
	grace := fs.Duration("grace", DefaultNodeGrace, "how long a shutdown waits after SIGTERM before SIGKILL")
	poll := fs.Duration("poll", 200*time.Millisecond, "how often the control directory is read")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *config == "" || *controlDir == "" || fs.NArg() > 0 {
		return errors.New("envoy-node: usage: -name <server> -config <nats.conf> -control-dir <dir> [flags]")
	}
	serverArgs := []string{*natsBin, "-c", *config}
	if *logFile != "" {
		serverArgs = append(serverArgs, "-l", *logFile)
	}
	s := &NodeSupervisor{Args: serverArgs, Stdout: os.Stdout, Stderr: os.Stderr, Grace: *grace, CgroupDir: *cgroupDir, ProcRoot: *procRoot}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := s.Start(); err != nil {
		return fmt.Errorf("envoy-node %s: %w", *name, err)
	}
	serveErr := s.serveControl(ctx, *controlDir, *stopFile, *poll)
	_, shutdownErr := s.Shutdown(context.WithoutCancel(ctx))
	if err := errors.Join(serveErr, shutdownErr); err != nil {
		return fmt.Errorf("envoy-node %s: %w", *name, err)
	}
	return nil
}

// RunReplicaCommand is `loadgen envoy-replica`: it supervises one replica of a program in a
// container of its own, and serves the driver's requests as RunNodeCommand does until a
// stop-supervisor request, the stop file, or SIGTERM. It starts the program, -program with no
// argument, only on a start request, with the settings of <control-dir>/env, which the driver
// writes, over its own environment, behind the delay proxies of <control-dir>/proxy.json, which
// the driver writes too; the program's standard output and error go to the -log file. A term
// request ends the program with SIGTERM, and SIGKILL after -grace, and answers how it ended;
// trace-on and trace-off send it SIGUSR1 and SIGUSR2, which turn fanoutproto's decision trace on
// and off; take-requests hands over what the proxies kept of the requests they relay,
// take-all-requests also those still awaiting their answers, and a reach request, whose targets
// follow its command's line, reaches NATS addresses through the proxies and directly.
func RunReplicaCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-replica", flag.ContinueOnError)
	name := fs.String("name", "", "the replica's instance id, as fanoutproto-0")
	program := fs.String("program", "", "the program's binary")
	controlDir := fs.String("control-dir", "", "the directory of this replica's env and proxy files, <tag>.req requests and <tag>.done answers")
	stopFile := fs.String("stop-file", "", "a file whose existence ends the supervisor")
	logFile := fs.String("log", "", "the program's log file")
	cgroupDir := fs.String("cgroup-dir", defaultCgroupDir, "the container's cgroup v2 directory")
	procRoot := fs.String("proc-root", defaultProcRoot, "the proc file system")
	grace := fs.Duration("grace", DefaultNodeGrace, "how long a term waits after SIGTERM before SIGKILL")
	poll := fs.Duration("poll", 200*time.Millisecond, "how often the control directory is read")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *program == "" || *controlDir == "" || *logFile == "" || fs.NArg() > 0 {
		return errors.New("envoy-replica: usage: -name <replica> -program <binary> -control-dir <dir> -log <file> [flags]")
	}
	log, err := os.OpenFile(*logFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("envoy-replica %s: %w", *name, err)
	}
	defer log.Close()
	// A writer that is no *os.File gives the program pipes, so its Wait, and so a term's or a kill's
	// answer, comes only once both of its streams reached their end in the log.
	out := struct{ io.Writer }{log}
	s := &NodeSupervisor{Args: []string{*program}, EnvFile: filepath.Join(*controlDir, "env"), ProxyFile: filepath.Join(*controlDir, "proxy.json"),
		Stdout: out, Stderr: out, Grace: *grace, CgroupDir: *cgroupDir, ProcRoot: *procRoot}
	defer s.closeProxies()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	serveErr := s.serveControl(ctx, *controlDir, *stopFile, *poll)
	_, shutdownErr := s.Shutdown(context.WithoutCancel(ctx))
	if err := errors.Join(serveErr, shutdownErr); err != nil {
		return fmt.Errorf("envoy-replica %s: %w", *name, err)
	}
	return nil
}

// RunProxiesCommand is `loadgen envoy-proxies`: it runs the delay proxies of each -proxy-file, on a
// native run every server's route proxies, in a container of their own, so that the CPU they spin
// holding each route's bytes falls in no NATS container's limits, and serves the driver's requests
// as RunNodeCommand does until a stop-supervisor request, the stop file, or SIGTERM. It starts every
// proxy at once and runs no program, so a read-cgroup answers its container's cgroup and how long
// its proxies have spun, and no process.
func RunProxiesCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-proxies", flag.ContinueOnError)
	name := fs.String("name", "", "the container's name, as route-proxies")
	controlDir := fs.String("control-dir", "", "the directory of this supervisor's <tag>.req requests and <tag>.done answers")
	var files []string
	fs.Func("proxy-file", "a proxy file whose delay proxies to run; once for each file", func(file string) error {
		files = append(files, file)
		return nil
	})
	stopFile := fs.String("stop-file", "", "a file whose existence ends the supervisor")
	cgroupDir := fs.String("cgroup-dir", defaultCgroupDir, "the container's cgroup v2 directory")
	poll := fs.Duration("poll", 200*time.Millisecond, "how often the control directory is read")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *controlDir == "" || len(files) == 0 || fs.NArg() > 0 {
		return errors.New("envoy-proxies: usage: -name <container> -control-dir <dir> -proxy-file <file> [-proxy-file <file>...] [flags]")
	}
	s := &NodeSupervisor{CgroupDir: *cgroupDir}
	defer s.closeProxies()
	for _, file := range files {
		proxies, err := startReplicaProxies(file)
		if err != nil {
			return fmt.Errorf("envoy-proxies %s: %w", *name, err)
		}
		s.mu.Lock()
		s.proxies = append(s.proxies, proxies...)
		s.mu.Unlock()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := s.serveControl(ctx, *controlDir, *stopFile, *poll); err != nil {
		return fmt.Errorf("envoy-proxies %s: %w", *name, err)
	}
	return nil
}

// serveControl answers the requests of dir, in tag order, until stop-supervisor, the stop file,
// or ctx ends.
func (s *NodeSupervisor) serveControl(ctx context.Context, dir, stopFile string, poll time.Duration) error {
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		reqs, err := filepath.Glob(filepath.Join(dir, "*.req"))
		if err != nil {
			return err
		}
		slices.Sort(reqs)
		for _, req := range reqs {
			end, err := s.answer(ctx, strings.TrimSuffix(req, ".req"))
			if err != nil || end {
				return err
			}
		}
		if stopFile != "" {
			if _, err := os.Stat(stopFile); err == nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// answer takes the request base+".req", runs its command, the file's first line, with the rest of
// the file as its body, and writes base+".done".
func (s *NodeSupervisor) answer(ctx context.Context, base string) (end bool, err error) {
	if err := os.Rename(base+".req", base+".taken"); err != nil {
		return false, err
	}
	data, err := os.ReadFile(base + ".taken")
	if err != nil {
		return false, err
	}
	command, body, _ := strings.Cut(string(data), "\n")
	a, end := s.do(ctx, strings.TrimSpace(command), []byte(body))
	data, err = json.Marshal(a)
	if err != nil {
		return false, err
	}
	// The driver sees <tag>.done only whole.
	if err := os.WriteFile(base+".done.next", append(data, '\n'), 0o644); err != nil {
		return false, err
	}
	return end, os.Rename(base+".done.next", base+".done")
}

// do runs command, with body where it takes one, and answers it; end says the command was
// stop-supervisor.
func (s *NodeSupervisor) do(ctx context.Context, command string, body []byte) (a nodeAnswer, end bool) {
	a.Command = command
	var state *os.ProcessState
	var cmdErr error
	switch command {
	case "start":
		cmdErr = s.Start()
	case "kill":
		state, cmdErr = s.Kill(ctx)
	case "term":
		state, cmdErr = s.Term(ctx)
	case "stop":
		cmdErr = s.Stop()
	case "continue":
		cmdErr = s.Continue()
	case "reload":
		cmdErr = s.Reload()
	case "trace-on":
		cmdErr = s.TraceOn()
	case "trace-off":
		cmdErr = s.TraceOff()
	case "restart":
		cmdErr = s.Restart(ctx)
	case "status":
	case "take-requests", "take-all-requests":
		a.Requests, cmdErr = s.takeRequests(command == "take-all-requests")
	case "reach":
		a.Reach, cmdErr = s.reach(ctx, body)
	case "read-cgroup":
		cgroup, cgroupErr := s.ReadCgroup()
		if cgroupErr == nil {
			a.Cgroup = &cgroup
		}
		s.mu.Lock()
		planned := s.plannedDown
		a.ProxySpinNS = proxiesSpun(s.proxies)
		s.mu.Unlock()
		var procErr error
		if len(s.Args) > 0 {
			var proc ProcSnapshot
			switch proc, procErr = s.ReadProc(); {
			case planned && errors.Is(procErr, errNodeNotRunning):
				a.PlannedDown, procErr = true, nil
			case procErr == nil:
				a.Proc = &proc
			}
		}
		cmdErr = errors.Join(cgroupErr, procErr)
	case "stop-supervisor":
		end = true
	default:
		cmdErr = fmt.Errorf("unknown command %q", command)
	}
	p := s.current()
	a.At, a.Exit = time.Now().UTC(), p.exit()
	if p != nil && a.Exit == nil {
		a.PID = p.cmd.Process.Pid
	}
	a.Running = a.PID != 0
	if state != nil {
		a.Ended = state.String()
	}
	if cmdErr != nil {
		a.Error = cmdErr.Error()
	}
	return a, end
}
