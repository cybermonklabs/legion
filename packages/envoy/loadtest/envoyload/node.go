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
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
// starts, kills, stops, continues, reloads, restarts and shuts it down, and reads its container's
// cgroup and its /proc files. Args is the process's command line; EnvFile, where set, is a JSON
// object of the settings each start adds to the supervisor's own environment; Grace is how long
// Shutdown waits after SIGTERM before SIGKILL (DefaultNodeGrace where 0); CgroupDir and ProcRoot are
// /sys/fs/cgroup and /proc where empty. FilesDir, where set, is the directory a files request
// writes the driver's files under: a NATS server's config and auth files, in a pod of its own.
// ProxyFile, where set, names the delay proxies a replica's program dials its NATS servers through
// (replicaProxyConfig), which its first start starts. Finish, where set, runs on stop-supervisor
// after the server's shutdown, and its object is the answer's Log.
type NodeSupervisor struct {
	Args      []string
	EnvFile   string
	Stdout    io.Writer
	Stderr    io.Writer
	Grace     time.Duration
	CgroupDir string
	ProcRoot  string
	FilesDir  string
	ProxyFile string
	Finish    func(context.Context) (*ObjectRef, error)

	mu          sync.Mutex
	proc        *nodeProcess
	plannedDown bool
	proxies     []replicaProxy
	// serveMu orders the requests of an HTTP control, as the control directory's tag order does.
	serveMu sync.Mutex
}

// replicaProxyConfig is a replica's proxy file: the round trip each proxy adds, and its routes.
type replicaProxyConfig struct {
	RoundTripMS float64             `json:"round_trip_ms"`
	Routes      []replicaProxyRoute `json:"routes"`
}

// replicaProxyRoute is one NATS server's proxy: the address the program dials and the server's.
type replicaProxyRoute struct {
	Server string `json:"server"`
	Listen string `json:"listen"`
	Target string `json:"target"`
}

// replicaProxy is one running delay proxy of a replica and the server it relays to.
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
	roundTrip := time.Duration(config.RoundTripMS * float64(time.Millisecond))
	proxies := make([]replicaProxy, 0, len(config.Routes))
	for _, route := range config.Routes {
		proxy, err := StartDelayProxy(route.Listen, route.Target, roundTrip)
		if err != nil {
			for _, started := range proxies {
				_ = started.proxy.Close()
			}
			return nil, fmt.Errorf("node: the delay proxy to %s: %w", route.Server, err)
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

// reachTarget is one address a reach request names: a NATS server's client, cluster or control
// port.
type reachTarget struct {
	Server  string `json:"server"`
	Port    string `json:"port"`
	Address string `json:"address"`
}

// NATSReach is one reach of a NATS pod's address: from where (driver, or a replica's instance id),
// the server, its port (client_via_proxy where a replica dialed its delay proxy to the client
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

// reachAddress dials address and waits, within reachTimeout, for it to answer as port does: a
// client or cluster port greets with an INFO line, and a control answers a status request. The time
// runs from the dial to the answer.
func reachAddress(ctx context.Context, server, port, address string) NATSReach {
	r := NATSReach{Server: server, Port: port, Address: address, At: time.Now().UTC()}
	ctx, cancel := context.WithTimeout(ctx, reachTimeout)
	defer cancel()
	start := time.Now()
	var err error
	if port == "control" {
		err = reachControl(ctx, address)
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

// reachControl posts status to the supervisor control at address and checks its answer.
func reachControl(ctx context.Context, address string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+address+"/status", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var a nodeAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&a); err != nil || a.Command != "status" {
		return fmt.Errorf("the control answered %d with no status answer (%v)", resp.StatusCode, err)
	}
	return nil
}

// reach reaches each target of body, a JSON object {"targets": [reachTarget]}, and each client
// target's server through the delay proxy ProxyFile names for it, which it starts where no start
// has yet.
func (s *NodeSupervisor) reach(ctx context.Context, body []byte) ([]NATSReach, error) {
	var request struct {
		Targets []reachTarget `json:"targets"`
	}
	if err := json.Unmarshal(body, &request); err != nil || len(request.Targets) == 0 {
		return nil, fmt.Errorf("node: the reach request names no target (%v)", err)
	}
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
					reach = append(reach, reachAddress(ctx, target.Server, "client_via_proxy", p.proxy.Addr()))
				}
			}
		}
		reach = append(reach, reachAddress(ctx, target.Server, target.Port, target.Address))
	}
	return reach, nil
}

// recordRequests starts keeping the requests through each proxy (DelayProxy.Record).
func (s *NodeSupervisor) recordRequests() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proxies == nil {
		return errors.New("node: no delay proxy runs")
	}
	for _, p := range s.proxies {
		p.proxy.Record()
	}
	return nil
}

// takeRequests is the requests each proxy kept since recordRequests, each naming its server, in
// the order they were read.
func (s *NodeSupervisor) takeRequests() ([]ProxyRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proxies == nil {
		return nil, errors.New("node: no delay proxy runs")
	}
	requests := []ProxyRequest{}
	for _, p := range s.proxies {
		for _, r := range p.proxy.Take() {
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

// writeFiles writes each file of body, a JSON object {"files": {path: content}} whose paths are
// relative to FilesDir, mode 0600, each whole before a server can read it. A path that leaves the
// directory is refused before any file is written.
func (s *NodeSupervisor) writeFiles(body []byte) error {
	if s.FilesDir == "" {
		return errors.New("node: this supervisor writes no files")
	}
	var request struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return fmt.Errorf("node: the files request is no JSON object of files: %w", err)
	}
	for name := range request.Files {
		if !filepath.IsLocal(name) {
			return fmt.Errorf("node: the file %q leaves the files directory", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(request.Files)) {
		path := filepath.Join(s.FilesDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path+".next", []byte(request.Files[name]), 0o600); err != nil {
			return err
		}
		if err := os.Rename(path+".next", path); err != nil {
			return err
		}
	}
	return nil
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

// nodeAnswer is the answer to one control request: the <tag>.done file, or the body of an HTTP
// control's answer. Exit is how the current process ended, where it has; Requests is what a
// replica's delay proxies kept (take-requests); Reach is each reach of a reach request; Log is the
// server log a NATS pod uploaded on stop-supervisor (NodeSupervisor.Finish).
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
	Requests    []ProxyRequest  `json:"requests,omitempty"`
	Reach       []NATSReach     `json:"reach,omitempty"`
	Log         *ObjectRef      `json:"log,omitempty"`
}

// RunNodeCommand is `loadgen envoy-node`: it supervises one server of the cluster and serves the
// driver's requests until a stop-supervisor request, the stop file, or SIGTERM. With -control-dir,
// where the server shares the driver's pod, it starts the server at once, and the driver writes a
// request as <control-dir>/<tag>.req holding one command (kill, term, stop, continue, restart,
// reload, read-cgroup or stop-supervisor), which the node renames <tag>.taken and answers in
// <tag>.done. With -control-addr, where the server runs in a pod of its own (runRemoteNode), it
// serves the same commands over HTTP, and files and status besides, and starts the server only on
// the driver's restart, once the driver sent its files.
func RunNodeCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-node", flag.ContinueOnError)
	name := fs.String("name", "", "the server's name, as nats-0")
	config := fs.String("config", "", "the server's rendered nats.conf")
	natsBin := fs.String("nats-bin", "nats-server", "the nats-server binary")
	controlDir := fs.String("control-dir", "", "the directory of this node's <tag>.req requests and <tag>.done answers")
	controlAddr := fs.String("control-addr", "", "the address of this node's HTTP control, in a pod of its own")
	stopFile := fs.String("stop-file", "", "a file whose existence ends the node")
	logFile := fs.String("log", "", "the server's log file; empty logs to standard error")
	cgroupDir := fs.String("cgroup-dir", defaultCgroupDir, "the container's cgroup v2 directory")
	procRoot := fs.String("proc-root", defaultProcRoot, "the proc file system")
	grace := fs.Duration("grace", DefaultNodeGrace, "how long a shutdown waits after SIGTERM before SIGKILL")
	poll := fs.Duration("poll", 200*time.Millisecond, "how often the control directory is read")
	var remote remoteNodeOptions
	fs.StringVar(&remote.Image, "nats-image", "", "with -control-addr: the NATS image, by digest, whose nats-server the node fetches to -nats-bin")
	fs.StringVar(&remote.Version, "nats-version", "", "with -control-addr: the version the fetched nats-server must report")
	fs.StringVar(&remote.Bucket, "bucket", os.Getenv("BUCKET"), "with -control-addr: the bucket the node writes its address and its log to")
	fs.StringVar(&remote.Prefix, "cluster-prefix", "", "with -control-addr: the run's cluster folder in the bucket (ClusterPrefix)")
	fs.StringVar(&remote.PodIP, "pod-ip", os.Getenv("POD_IP"), "with -control-addr: the pod's IP, which the server listens on")
	fs.StringVar(&remote.PodUID, "pod-uid", os.Getenv("POD_UID"), "with -control-addr: the pod's UID")
	fs.StringVar(&remote.PodName, "pod-name", os.Getenv("POD_NAME"), "with -control-addr: the pod's name")
	fs.StringVar(&remote.Job, "job-name", os.Getenv("JOB_NAME"), "with -control-addr: the name of the pod's Job")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *config == "" || (*controlDir == "") == (*controlAddr == "") || fs.NArg() > 0 {
		return errors.New("envoy-node: usage: -name <server> -config <nats.conf> (-control-dir <dir> | -control-addr <addr> [remote flags]) [flags]")
	}
	serverArgs := []string{*natsBin, "-c", *config}
	if *logFile != "" {
		serverArgs = append(serverArgs, "-l", *logFile)
	}
	s := &NodeSupervisor{Args: serverArgs, Stdout: os.Stdout, Stderr: os.Stderr, Grace: *grace, CgroupDir: *cgroupDir, ProcRoot: *procRoot}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if *controlAddr != "" {
		remote.Server, remote.ControlAddr, remote.Bin, remote.Log = *name, *controlAddr, *natsBin, *logFile
		s.FilesDir = filepath.Dir(*config)
		if err := runRemoteNode(ctx, s, remote); err != nil {
			return fmt.Errorf("envoy-node %s: %w", *name, err)
		}
		return nil
	}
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
// record-requests and take-requests read what the proxies relay, and a reach request, whose
// targets follow its command's line, reaches NATS addresses through the proxies and directly.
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

// serveHTTP answers each request of the HTTP control on listener, POST /<command> with the
// command's body, one at a time, until stop-supervisor or ctx ends.
func (s *NodeSupervisor) serveHTTP(ctx context.Context, listener net.Listener) error {
	ended := make(chan struct{})
	var once sync.Once
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(rw, "node: the control takes POST /<command>", http.StatusMethodNotAllowed)
				return
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
			if err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
			s.serveMu.Lock()
			a, end := s.do(r.Context(), strings.TrimPrefix(r.URL.Path, "/"), body)
			s.serveMu.Unlock()
			rw.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(rw).Encode(a)
			if end {
				once.Do(func() { close(ended) })
			}
		}),
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
	case <-ended:
	case err := <-served:
		return err
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return server.Shutdown(shutdown)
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
	case "restart":
		cmdErr = s.Restart(ctx)
	case "status":
	case "files":
		cmdErr = s.writeFiles(body)
	case "record-requests":
		cmdErr = s.recordRequests()
	case "take-requests":
		a.Requests, cmdErr = s.takeRequests()
	case "reach":
		a.Reach, cmdErr = s.reach(ctx, body)
	case "read-cgroup":
		cgroup, cgroupErr := s.ReadCgroup()
		proc, procErr := s.ReadProc()
		s.mu.Lock()
		planned := s.plannedDown
		s.mu.Unlock()
		if planned && errors.Is(procErr, errNodeNotRunning) {
			a.PlannedDown = true
			procErr = nil
		}
		if cgroupErr == nil {
			a.Cgroup = &cgroup
		}
		if procErr == nil && !a.PlannedDown {
			a.Proc = &proc
		}
		cmdErr = errors.Join(cgroupErr, procErr)
	case "stop-supervisor":
		end = true
		if s.Finish != nil {
			_, shutdownErr := s.Shutdown(ctx)
			var finishErr error
			a.Log, finishErr = s.Finish(ctx)
			cmdErr = errors.Join(shutdownErr, finishErr)
		}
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
