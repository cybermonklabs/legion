package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// nodeStandIn stands in for nats-server: it says ready, records SIGHUP, and exits 0 on SIGTERM.
const nodeStandIn = `trap 'echo hup' HUP
trap 'echo term; exit 0' TERM
echo ready
while :; do sleep 0.05; done`

// nodeTestOutput is a stand-in server's output, safe to read while the server writes it.
type nodeTestOutput struct{ logtest.Buffer }

// lines is how many times word ends a line of the output.
func (o *nodeTestOutput) lines(word string) int {
	return strings.Count(o.String(), word+"\n")
}

// nodeProcState is the state letter of /proc/<pid>/stat, or "" once the process is gone.
func nodeProcState(pid int) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return ""
	}
	line := string(data)
	if f := strings.Fields(line[strings.LastIndexByte(line, ')')+1:]); len(f) > 0 {
		return f[0]
	}
	return ""
}

func TestTheNodeSupervisorKillsStopsAndRestartsItsServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	out := &nodeTestOutput{}
	s := &NodeSupervisor{Args: []string{"/bin/sh", "-c", nodeStandIn}, Stdout: out, Stderr: out, Grace: 10 * time.Second}
	t.Cleanup(func() { _, _ = s.Shutdown(context.Background()) })

	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	first := s.PID()
	if first == 0 || !s.Running() {
		t.Fatalf("after Start: pid %d, running %t", first, s.Running())
	}
	testwait.Eventually(t, "the server to start", func() bool { return out.lines("ready") == 1 })
	if err := s.Start(); err == nil {
		t.Error("a second Start while the server runs did not fail")
	}

	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "SIGSTOP to stop the server", func() bool { return nodeProcState(first) == "T" })
	if !s.Running() || s.PID() != first {
		t.Errorf("a stopped server: pid %d, running %t; want pid %d running", s.PID(), s.Running(), first)
	}
	if err := s.Continue(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "SIGCONT to resume the server", func() bool {
		state := nodeProcState(first)
		return state != "" && state != "T"
	})

	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the server to record SIGHUP", func() bool { return out.lines("hup") == 1 })

	state, err := s.Kill(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ws, ok := state.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Errorf("Kill: the server ended %v, want killed by SIGKILL", state)
	}
	if s.Running() || s.PID() != 0 {
		t.Errorf("a killed server: pid %d, running %t", s.PID(), s.Running())
	}
	if err := s.Reload(); !errors.Is(err, errNodeNotRunning) {
		t.Errorf("Reload of a killed server: %v, want errNodeNotRunning", err)
	}

	// Restart of a killed server starts it; of a running one, ends it with SIGTERM first.
	if err := s.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	second := s.PID()
	if second == 0 || second == first {
		t.Fatalf("after Restart: pid %d, want a new pid other than %d", second, first)
	}
	testwait.Eventually(t, "the restarted server to start", func() bool { return out.lines("ready") == 2 })
	if err := s.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	third := s.PID()
	if third == 0 || third == second || out.lines("term") != 1 {
		t.Fatalf("after a second Restart: pid %d (was %d), %d SIGTERM records", third, second, out.lines("term"))
	}
	testwait.Eventually(t, "the server to start a third time", func() bool { return out.lines("ready") == 3 })

	// The control directory: a reload request, then stop-supervisor, each answered in <tag>.done.
	dir := t.TempDir()
	for tag, command := range map[string]string{"a": "reload", "b": "stop-supervisor"} {
		if err := os.WriteFile(filepath.Join(dir, tag+".req"), []byte(command+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.serveControl(ctx, dir, "", 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	for tag, command := range map[string]string{"a": "reload", "b": "stop-supervisor"} {
		data, err := os.ReadFile(filepath.Join(dir, tag+".done"))
		if err != nil {
			t.Fatal(err)
		}
		var a nodeAnswer
		if err := json.Unmarshal(data, &a); err != nil {
			t.Fatal(err)
		}
		if a.Command != command || a.Error != "" || a.PID != third || !a.Running {
			t.Errorf("%s.done = %+v, want %s answered with pid %d running", tag, a, command, third)
		}
	}
	testwait.Eventually(t, "the server to record the requested SIGHUP", func() bool { return out.lines("hup") == 2 })

	state, err = s.Shutdown(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Exited() || state.ExitCode() != 0 || out.lines("term") != 2 {
		t.Errorf("Shutdown: the server ended %v with %d SIGTERM records, want exit 0 from its trap", state, out.lines("term"))
	}
	if s.Running() {
		t.Error("the server runs after Shutdown")
	}
}

func TestNodeResourceAnswersDistinguishPlannedOutageFromDeath(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cgroup := t.TempDir()
	writeTestFiles(t, cgroup, map[string][]byte{
		"memory.current": capturedBytes(t, "node/memory.current"),
		"memory.stat":    capturedBytes(t, "node/memory.stat"),
	})
	s := &NodeSupervisor{Args: []string{"/bin/sh", "-c", "exec sleep 60"}, CgroupDir: cgroup}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), DefaultNodeGrace+killGrace)
		defer cancel()
		_, _ = s.Shutdown(cleanup)
	})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	index := 0
	request := func(command string) nodeAnswer {
		t.Helper()
		index++
		base := filepath.Join(dir, strconv.Itoa(index))
		if err := os.WriteFile(base+".req", []byte(command), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.answer(ctx, base); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(base + ".done")
		if err != nil {
			t.Fatal(err)
		}
		var answer nodeAnswer
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Running != (answer.PID != 0) {
			t.Errorf("one node answer contradicts its PID snapshot: %+v", answer)
		}
		return answer
	}
	if live := request("read-cgroup"); live.Error != "" || live.Proc == nil || live.PlannedDown {
		t.Fatalf("live resource read: %+v", live)
	}
	if killed := request("kill"); killed.Error != "" || killed.Running {
		t.Fatalf("planned kill: %+v", killed)
	}
	if down := request("read-cgroup"); down.Error != "" || !down.PlannedDown || down.Proc != nil ||
		down.Cgroup == nil || down.Cgroup.MemoryCurrent != 22736896 {
		t.Fatalf("planned outage lost container memory or invented a live process: %+v", down)
	}
	if err := os.Remove(filepath.Join(cgroup, "memory.current")); err != nil {
		t.Fatal(err)
	}
	if broken := request("read-cgroup"); broken.Error == "" {
		t.Fatal("the planned outage hid a cgroup read failure")
	}
	writeTestFiles(t, cgroup, map[string][]byte{"memory.current": capturedBytes(t, "node/memory.current")})
	if restarted := request("restart"); restarted.Error != "" || !restarted.Running {
		t.Fatalf("restart: %+v", restarted)
	}
	if live := request("read-cgroup"); live.Error != "" || live.Proc == nil || live.PlannedDown {
		t.Fatalf("restarted resource read: %+v", live)
	}
	s.ProcRoot = t.TempDir()
	if broken := request("read-cgroup"); broken.Error == "" || broken.PlannedDown {
		t.Fatal("a live proc read failure was mistaken for a planned outage")
	}
	s.ProcRoot = ""
	if err := s.signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if dead := request("read-cgroup"); dead.Error == "" || dead.PlannedDown || dead.Proc != nil {
		t.Fatalf("an unexpected death was hidden: %+v", dead)
	}
}

// A read-cgroup answer on the shared volume carries the container's memory.max and memory.events
// and the GOMEMLIMIT of the running server's own environment.
func TestANodeAnswerCarriesTheContainersMemoryAndTheServersGoMemLimit(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cgroup := t.TempDir()
	writeTestFiles(t, cgroup, map[string][]byte{
		"memory.current": capturedBytes(t, "node/memory.current"),
		"memory.stat":    capturedBytes(t, "node/memory.stat"),
		"memory.max":     []byte("10737418240\n"),
		"memory.events":  []byte("low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n"),
	})
	s := &NodeSupervisor{Args: []string{"/bin/sh", "-c", "GOMEMLIMIT=8192MiB exec sleep 60"}, CgroupDir: cgroup}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), DefaultNodeGrace+killGrace)
		defer cancel()
		_, _ = s.Shutdown(cleanup)
	})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	// The shell's own environment lacks the variable until it execs sleep.
	testwait.Eventually(t, "the server to exec sleep", func() bool {
		comm, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(s.PID()), "comm"))
		return string(comm) == "sleep\n"
	})
	base := filepath.Join(t.TempDir(), "1")
	if err := os.WriteFile(base+".req", []byte("read-cgroup"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.answer(ctx, base); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(base + ".done")
	if err != nil {
		t.Fatal(err)
	}
	var a nodeAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	if a.Error != "" || a.Cgroup == nil || a.Cgroup.MemoryMax == nil || *a.Cgroup.MemoryMax != "10737418240" ||
		a.Cgroup.MemoryEvents == nil || a.Cgroup.MemoryEvents["oom_kill"] != 0 || a.Proc == nil || a.Proc.GoMemLimit == nil || *a.Proc.GoMemLimit != "8192MiB" {
		t.Errorf("the answer %s, want memory.max 10737418240, memory.events with oom_kill 0 and GOMEMLIMIT 8192MiB", raw)
	}
}
