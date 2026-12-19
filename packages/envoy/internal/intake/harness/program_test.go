//go:build intake_harness && unix

package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// Program is one restartable program. Its exported fields describe the current
// instance; change Env only while it is stopped. Methods are not concurrent.
type Program struct {
	Name           string
	Binary         string
	Args           []string
	Env            map[string]string
	MetricsAddress string
	Address        string
	LogPath        string

	stack            *Stack
	prepare          func(testing.TB, *Program)
	readyPath        string
	healthyBody      bool
	readyTimeout     time.Duration
	generation       int
	current          *instance
	port             *cmdtest.HeldPort
	buildEnvironment bool
}

type instance struct {
	cmd      *exec.Cmd
	done     chan struct{}
	children map[int]string
	started  string
	exit     int
}

// Start starts a stopped program and waits for its own readiness surface.
func (p *Program) Start(t testing.TB) {
	t.Helper()
	if p.running() {
		t.Fatalf("%s is already running", p.Name)
	}
	if p.prepare != nil {
		p.prepare(t, p)
	}
	p.launch(t)
	bound := p.readyTimeout
	if bound == 0 {
		bound = time.Minute
	}
	p.await(t, bound, "readiness", func() bool {
		body, status := getHTTP("http://" + p.MetricsAddress + p.readyPath)
		if status != http.StatusOK {
			return false
		}
		if !p.healthyBody {
			return true
		}
		// Each answer decodes into its own zero Health, so an empty, null or
		// status-less /healthz body cannot pass on the status /readyz gave.
		var ready listenerwire.Health
		if json.Unmarshal(body, &ready) != nil || ready.Status != listenerwire.HealthHealthy {
			return false
		}
		body, status = getHTTP("http://" + p.MetricsAddress + "/healthz")
		var health listenerwire.Health
		return status == http.StatusOK && json.Unmarshal(body, &health) == nil && health.Status == listenerwire.HealthHealthy
	})
}

func (p *Program) launch(t testing.TB) {
	t.Helper()
	p.generation++
	p.LogPath = filepath.Join(p.stack.Dir, "logs", fmt.Sprintf("%s-%d.log", p.Name, p.generation))
	file, err := os.OpenFile(p.LogPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(p.Binary, p.Args...)
	base := p.stack.runtimeEnv
	if p.buildEnvironment {
		base = p.stack.env
	}
	cmd.Dir, cmd.Env = p.stack.module, environment(base, p.Env)
	cmd.Stdout, cmd.Stderr = file, file
	if p.port != nil {
		p.port.Pass(cmd, "DISPATCH_LISTEN_FD")
	}
	err = cmd.Start()
	cmdtest.CloseExtraFiles(cmd)
	if err != nil {
		_ = file.Close()
		t.Fatalf("start %s: %v", p.Name, err)
	}
	in := &instance{cmd: cmd, done: make(chan struct{}), children: map[int]string{}}
	if row, ok := readProcess(cmd.Process.Pid); ok {
		in.started = row.started
	}
	p.current = in
	p.stack.instances = append(p.stack.instances, in)
	go func() {
		_ = cmd.Wait()
		in.exit = cmd.ProcessState.ExitCode()
		_ = file.Close()
		close(in.done)
	}()
}

func (p *Program) running() bool {
	if p.current == nil {
		return false
	}
	select {
	case <-p.current.done:
		return false
	default:
		return true
	}
}

func (p *Program) await(t testing.TB, bound time.Duration, what string, condition func() bool) {
	t.Helper()
	ok := testwait.Holds(waitBound(t, bound), 100*time.Millisecond, func() bool {
		p.rememberChildren(t)
		return !p.running() || condition()
	})
	if !ok || !p.running() {
		t.Fatalf("%s did not reach %s (log %s):\n%s", p.Name, what, p.LogPath, p.LogTail(80))
	}
}

// Stop sends SIGTERM, resumes a paused process, and waits for its exit. A forced
// stop fails the test rather than passing a drain that never finished.
func (p *Program) Stop(t testing.TB) int {
	t.Helper()
	if p.current == nil {
		t.Fatalf("%s has never started", p.Name)
	}
	p.rememberChildren(t)
	if p.running() {
		_ = p.current.cmd.Process.Signal(syscall.SIGCONT)
		if err := p.current.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("stop %s: %v", p.Name, err)
		}
	}
	if !awaitExit(p.current, waitBound(t, 40*time.Second)) {
		_ = p.current.cmd.Process.Kill()
		<-p.current.done
		t.Errorf("%s needed SIGKILL after SIGTERM:\n%s", p.Name, p.LogTail(80))
	}
	stopChildren(t, p.current.children)
	return p.current.exit
}

// Kill sends SIGKILL to the exact PID and waits before a subsequent Start.
func (p *Program) Kill(t testing.TB) {
	t.Helper()
	if !p.running() {
		t.Fatalf("%s is not running", p.Name)
	}
	p.rememberChildren(t)
	if err := p.current.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill %s: %v", p.Name, err)
	}
	if !awaitExit(p.current, waitBound(t, 10*time.Second)) {
		t.Fatalf("%s did not exit after SIGKILL:\n%s", p.Name, p.LogTail(80))
	}
	stopChildren(t, p.current.children)
}

// Rollout makes the replacement ready on fresh ports before draining the old PID.
func (p *Program) Rollout(t testing.TB) {
	t.Helper()
	if p.prepare == nil || !p.running() {
		t.Fatalf("%s cannot roll out without a running instance and fresh-port setup", p.Name)
	}
	old := *p
	t.Cleanup(func() {
		if old.running() {
			old.Stop(t)
		}
	})
	p.Env = cloneMap(p.Env)
	p.current = nil
	p.Start(t)
	old.Stop(t)
}

// Signal sends sig to the current exact PID, including SIGSTOP and SIGCONT.
func (p *Program) Signal(t testing.TB, sig syscall.Signal) {
	t.Helper()
	if !p.running() {
		t.Fatalf("%s is not running", p.Name)
	}
	if err := p.current.cmd.Process.Signal(sig); err != nil {
		t.Fatalf("signal %s: %v", p.Name, err)
	}
}

// PID is the current process's exact PID, or zero before its first start.
func (p *Program) PID() int {
	if p.current == nil {
		return 0
	}
	return p.current.cmd.Process.Pid
}

// LogTail reads at most the final 128 KiB of the current instance's log.
func (p *Program) LogTail(n int) string {
	if n <= 0 {
		return ""
	}
	file, err := os.Open(p.LogPath)
	if err != nil {
		return "[log unavailable]"
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "[log unavailable]"
	}
	_, _ = file.Seek(max(0, info.Size()-(128<<10)), io.SeekStart)
	data, err := io.ReadAll(file)
	if err != nil {
		return "[log unreadable]"
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return p.stack.clean(strings.Join(lines, "\n"))
}

func getHTTP(address string) ([]byte, int) {
	response, err := localHTTP.Get(address)
	if err != nil {
		return nil, 0
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return data, response.StatusCode
}

var localHTTP = &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, Timeout: 2 * time.Second}

func awaitExit(in *instance, bound time.Duration) bool {
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-in.done:
		return true
	case <-timer.C:
		return false
	}
}

func waitBound(t testing.TB, bound time.Duration) time.Duration {
	if deadline, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		if end, set := deadline.Deadline(); set {
			return max(time.Millisecond, min(bound, time.Until(end)-10*time.Second))
		}
	}
	return bound
}

// Remember start identities as well as PIDs: a later cleanup must not signal a
// different process that reused an exited child's PID.
func (p *Program) rememberChildren(t testing.TB) {
	t.Helper()
	if !p.running() {
		return
	}
	rows, err := processTable()
	if err != nil {
		t.Errorf("read owned process tree: %v", err)
		return
	}
	if root, ok := rows[p.PID()]; !ok || root.started != p.current.started {
		return
	}
	for pid, row := range rows {
		for parent, seen := row.parent, map[int]bool{}; parent > 1 && !seen[parent]; parent = rows[parent].parent {
			if parent == p.PID() {
				p.current.children[pid] = row.started
				break
			}
			seen[parent] = true
		}
	}
}

type processRow struct {
	parent  int
	started string
	state   string
	command string
}

func stopChildren(t testing.TB, children map[int]string) {
	t.Helper()
	alive := func(pid int, started string) bool {
		row, ok := readProcess(pid)
		if ok && row.started == started && strings.HasPrefix(row.state, "Z") {
			reapChild(pid)
			return false
		}
		return ok && row.started == started
	}
	for pid, started := range children {
		if alive(pid, started) {
			_ = syscall.Kill(pid, syscall.SIGCONT)
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
	if !testwait.Holds(waitBound(t, 5*time.Second), 100*time.Millisecond, func() bool {
		for pid, started := range children {
			if alive(pid, started) {
				return false
			}
		}
		return true
	}) {
		for pid, started := range children {
			if alive(pid, started) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}
	if !testwait.Holds(waitBound(t, 5*time.Second), 100*time.Millisecond, func() bool {
		for pid, started := range children {
			if alive(pid, started) {
				return false
			}
		}
		return true
	}) {
		t.Error("owned child processes did not stop")
	}
}

var postgresURL = regexp.MustCompile(`postgres(?:ql)?://[^\s"']+`)
var jwtToken = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)

func (s *Stack) clean(text string) string {
	for _, secret := range s.secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[credential withheld]")
		}
	}
	return jwtToken.ReplaceAllString(postgresURL.ReplaceAllString(text, "[database URL withheld]"), "[token withheld]")
}
