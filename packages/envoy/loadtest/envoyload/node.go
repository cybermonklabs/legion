package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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

// Defaults of a NodeSupervisor and of `loadgen envoy-node`.
const (
	DefaultNodeGrace = 20 * time.Second
	defaultCgroupDir = "/sys/fs/cgroup"
	defaultProcRoot  = "/proc"
)

// errNodeNotRunning is a signal asked of a server that is not running.
var errNodeNotRunning = errors.New("the server is not running")

// NodeSupervisor supervises one server process of the cluster: it starts, kills, stops,
// continues, reloads, restarts and shuts it down, and reads its container's cgroup and its
// /proc files. Args is the server's command line; Grace is how long Shutdown waits after SIGTERM
// before SIGKILL (DefaultNodeGrace where 0); CgroupDir and ProcRoot are /sys/fs/cgroup and /proc
// where empty.
type NodeSupervisor struct {
	Args      []string
	Stdout    io.Writer
	Stderr    io.Writer
	Grace     time.Duration
	CgroupDir string
	ProcRoot  string

	mu          sync.Mutex
	proc        *nodeProcess
	plannedDown bool
}

// nodeProcess is one start of the server. state is set before done closes.
type nodeProcess struct {
	cmd   *exec.Cmd
	done  chan struct{}
	state *os.ProcessState
}

// Start starts the server; it refuses while one runs.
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
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("node: starting %s: %w", s.Args[0], err)
	}
	p := &nodeProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		p.state = cmd.ProcessState
		close(p.done)
	}()
	s.proc, s.plannedDown = p, false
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
		s.mu.Lock()
		if s.proc == p {
			s.plannedDown = true
		}
		s.mu.Unlock()
		return p.state, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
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

// nodeAnswer is the <tag>.done file of one control request.
type nodeAnswer struct {
	Command     string          `json:"command"`
	At          time.Time       `json:"at"`
	PID         int             `json:"pid"`
	Running     bool            `json:"running"`
	PlannedDown bool            `json:"planned_down,omitempty"`
	Ended       string          `json:"ended,omitempty"`
	Error       string          `json:"error,omitempty"`
	Cgroup      *CgroupSnapshot `json:"cgroup,omitempty"`
	Proc        *ProcSnapshot   `json:"proc,omitempty"`
}

// RunNodeCommand is `loadgen envoy-node`: it starts one server of the cluster and serves the
// driver's requests until a stop-supervisor request, the stop file, or SIGTERM. The driver
// writes a request as <control-dir>/<tag>.req holding one command (kill, stop, continue,
// restart, reload, read-cgroup or stop-supervisor); the node renames it <tag>.taken and answers
// in <tag>.done.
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

// answer takes the request base+".req", runs its command and writes base+".done".
func (s *NodeSupervisor) answer(ctx context.Context, base string) (end bool, err error) {
	if err := os.Rename(base+".req", base+".taken"); err != nil {
		return false, err
	}
	body, err := os.ReadFile(base + ".taken")
	if err != nil {
		return false, err
	}
	a := nodeAnswer{Command: strings.TrimSpace(string(body))}
	var state *os.ProcessState
	var cmdErr error
	switch a.Command {
	case "kill":
		state, cmdErr = s.Kill(ctx)
	case "stop":
		cmdErr = s.Stop()
	case "continue":
		cmdErr = s.Continue()
	case "reload":
		cmdErr = s.Reload()
	case "restart":
		cmdErr = s.Restart(ctx)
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
	default:
		cmdErr = fmt.Errorf("unknown command %q", a.Command)
	}
	a.At, a.PID = time.Now().UTC(), s.PID()
	a.Running = a.PID != 0
	if state != nil {
		a.Ended = state.String()
	}
	if cmdErr != nil {
		a.Error = cmdErr.Error()
	}
	data, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	// The driver sees <tag>.done only whole.
	if err := os.WriteFile(base+".done.next", append(data, '\n'), 0o644); err != nil {
		return false, err
	}
	return end, os.Rename(base+".done.next", base+".done")
}
