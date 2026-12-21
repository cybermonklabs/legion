package envoyload

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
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

// A replica's supervisor starts no program until a start request, which runs the program with the
// settings of its environment file over the supervisor's own environment, and refuses, naming the
// file, where it cannot read one. A term request ends the program as a shutdown does and answers
// how it ended, as a kill request answers the signal that ended it; a read after either is a
// planned end's, with the container's memory and CPU still read, and a term of no program fails.
func TestAReplicaSupervisorStartsItsProgramOnRequestAndEndsItOnTerm(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cgroup := t.TempDir()
	writeTestFiles(t, cgroup, map[string][]byte{
		"memory.current": capturedBytes(t, "node/memory.current"),
		"memory.stat":    capturedBytes(t, "node/memory.stat"),
		"memory.max":     []byte("8589934592\n"),
		"cpu.max":        []byte("200000 100000\n"),
		"cpu.stat":       []byte("usage_usec 4200000\nuser_usec 4000000\nsystem_usec 200000\n"),
	})
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	out := &nodeTestOutput{}
	s := &NodeSupervisor{Args: []string{"/bin/sh", "-c", `echo "setting $REPLICA_TEST_SETTING"; trap 'echo term; exit 0' TERM; while :; do sleep 0.05; done`},
		EnvFile: envFile, Stdout: out, Stderr: out, Grace: 10 * time.Second, CgroupDir: cgroup}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), DefaultNodeGrace+killGrace)
		defer cancel()
		_, _ = s.Shutdown(cleanup)
	})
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
		return answer
	}

	if refused := request("start"); refused.Error == "" || refused.Running || !strings.Contains(refused.Error, envFile) {
		t.Errorf("a start with no environment file answers %+v, want a refusal naming %s", refused, envFile)
	}
	if err := os.WriteFile(envFile, []byte(`{"REPLICA_TEST_SETTING":"from-the-file"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if started := request("start"); started.Error != "" || !started.Running || started.PID == 0 || started.Exit != nil {
		t.Fatalf("start answers %+v, want the program running", started)
	}
	testwait.Eventually(t, "the program to read its setting", func() bool { return out.lines("setting from-the-file") == 1 })
	live := request("read-cgroup")
	if c := live.Cgroup; live.Error != "" || live.Proc == nil || c == nil || c.CPUUsageUsec == nil || *c.CPUUsageUsec != 4200000 ||
		c.CPUMax == nil || c.CPUMax.QuotaUsec == nil || *c.CPUMax.QuotaUsec != 200000 || c.CPUMax.PeriodUsec != 100000 {
		t.Errorf("a read of the running program answers %s, want its container's cpu.max 200000/100000 and usage_usec 4200000", workloadRaw(live))
	}

	ended := request("term")
	if ended.Error != "" || ended.Running || ended.Ended == "" || ended.Exit == nil || ended.Exit.ExitCode == nil || *ended.Exit.ExitCode != 0 || out.lines("term") != 1 {
		t.Errorf("term answers %s, want the program's exit 0 from its trap", workloadRaw(ended))
	}
	if down := request("read-cgroup"); down.Error != "" || !down.PlannedDown || down.Proc != nil || down.Cgroup == nil || down.Cgroup.CPUUsageUsec == nil || down.Exit == nil {
		t.Errorf("a read after term answers %s, want the planned end with the container's memory and CPU", workloadRaw(down))
	}
	if again := request("term"); again.Error == "" {
		t.Errorf("a term of no program answers %+v, want a failure", again)
	}

	if restarted := request("start"); restarted.Error != "" || !restarted.Running {
		t.Fatalf("a second start answers %+v", restarted)
	}
	killed := request("kill")
	if killed.Error != "" || killed.Running || killed.Exit == nil || killed.Exit.Signal == nil || *killed.Exit.Signal != syscall.SIGKILL.String() || killed.Exit.ExitCode != nil {
		t.Errorf("kill answers %s, want the program killed by SIGKILL", workloadRaw(killed))
	}
}

// nodeTestProxyTarget is a listener that sends each line its one connection reads to got, and
// skips the payload line of a PUB.
func nodeTestProxyTarget(t *testing.T) (string, <-chan string) {
	t.Helper()
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = target.Close() })
	got := make(chan string, 4)
	go func() {
		conn, err := target.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		lines := bufio.NewReader(conn)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			got <- strings.TrimSpace(line)
			if strings.HasPrefix(line, "PUB ") {
				_, _ = lines.ReadString('\n')
			}
		}
	}()
	return target.Addr().String(), got
}

// The route-proxies container's supervisor runs every server's route delay proxies, from each
// server's proxy file, in a container of their own, so no proxy spins inside a NATS container's
// limits: a peer's route that dials one reaches that server's cluster port at its link's round
// trip. A route speaks no client protocol, so no proxy keeps a request; the supervisor runs no
// program, so a read of its container answers its cgroup, no process, and how long its proxies
// spun holding the routes' bytes. A NATS server's node takes no proxy file.
func TestTheRouteProxiesSupervisorRunsEachServersRouteProxies(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cgroup := t.TempDir()
	writeTestFiles(t, cgroup, map[string][]byte{
		"memory.current": capturedBytes(t, "node/memory.current"),
		"memory.stat":    capturedBytes(t, "node/memory.stat"),
		"cpu.stat":       []byte("usage_usec 1000\n"),
	})
	dir := t.TempDir()
	args := []string{"-name", "route-proxies", "-control-dir", dir, "-stop-file", filepath.Join(dir, "stop"), "-cgroup-dir", cgroup, "-poll", "20ms"}
	listens := map[string]string{}
	gots := map[string]<-chan string{}
	for _, server := range []string{"nats-0", "nats-1"} {
		target, got := nodeTestProxyTarget(t)
		listens[server], gots[server] = freeLoopbackAddr(t), got
		name := "route-proxy-" + server + ".json"
		writeTestFiles(t, dir, map[string][]byte{
			name: []byte(`{"round_trip_ms":0,"cluster":true,"routes":[{"server":"` + server + `","from":"nats-2","listen":"` + listens[server] + `","target":"` + target + `","round_trip_ms":40}]}`),
		})
		args = append(args, "-proxy-file", filepath.Join(dir, name))
	}
	ended := make(chan error, 1)
	go func() { ended <- RunProxiesCommand(args) }()
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600)
		<-ended
	})
	for _, server := range []string{"nats-0", "nats-1"} {
		route := testwait.Until(t, server+"'s route proxy to listen", func() (net.Conn, bool) {
			conn, err := net.Dial("tcp", listens[server])
			return conn, err == nil
		})
		defer route.Close()
		sent := time.Now()
		if _, err := io.WriteString(route, "PUB $JS.API.STREAM.INFO.ENVOY_MAILBOXES _INBOX.r.1 0\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		select {
		case line := <-gots[server]:
			if line != "PUB $JS.API.STREAM.INFO.ENVOY_MAILBOXES _INBOX.r.1 0" {
				t.Errorf("%s's cluster port read %q", server, line)
			}
			if took := time.Since(sent); took < 20*time.Millisecond {
				t.Errorf("%s's route bytes crossed in %s, want at least half of the 40ms round trip", server, took)
			}
		case <-ctx.Done():
			t.Fatalf("nothing crossed %s's route proxy", server)
		}
	}
	if taken, err := askControl(ctx, dir, "1-take", "take-requests", nil); err != nil || len(taken.Requests) != 0 {
		t.Errorf("take-requests answers %s (%v), want no request of a route", workloadRaw(taken), err)
	}
	read, err := askControl(ctx, dir, "2-read", "read-cgroup", nil)
	if err != nil || read.Cgroup == nil || read.Cgroup.CPUUsageUsec == nil || *read.Cgroup.CPUUsageUsec != 1000 || read.Proc != nil || read.Running ||
		read.ProxySpinNS == nil || *read.ProxySpinNS == 0 {
		t.Errorf("read-cgroup answers %s (%v), want its container's cgroup, no process and how long the route proxies spun", workloadRaw(read), err)
	}
	nodeDir := t.TempDir()
	writeTestFiles(t, nodeDir, map[string][]byte{"stop": nil})
	if err := RunNodeCommand([]string{"-name", "nats-0", "-config", filepath.Join(nodeDir, "nats-0.conf"), "-nats-bin", "/bin/true", "-control-dir", nodeDir,
		"-stop-file", filepath.Join(nodeDir, "stop"), "-proxy-file", filepath.Join(dir, "route-proxy-nats-0.json")}); err == nil || !strings.Contains(err.Error(), "-proxy-file") {
		t.Errorf("envoy-node with a proxy file answers %v, want its refusal of -proxy-file", err)
	}
}

// A replica's proxy file that says to record has its proxies keep each publish from the program's
// first start, so the run's trace begins with fan-out's first request.
func TestAReplicasProxiesRecordFromItsFirstStart(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	target, got := nodeTestProxyTarget(t)
	dir := t.TempDir()
	listen := freeLoopbackAddr(t)
	writeTestFiles(t, dir, map[string][]byte{
		"env":        []byte(`{}`),
		"proxy.json": []byte(`{"round_trip_ms":4,"record":true,"routes":[{"server":"nats-0","listen":"` + listen + `","target":"` + target + `"}]}`),
	})
	program := `exec 3<>/dev/tcp/` + strings.Replace(listen, ":", "/", 1) + `; printf 'PUB $KV.envoy_fanout.owner.0 0\r\n\r\n' >&3; sleep 30`
	s := &NodeSupervisor{Args: []string{"/bin/bash", "-c", program}, EnvFile: filepath.Join(dir, "env"), ProxyFile: filepath.Join(dir, "proxy.json"), Grace: time.Second}
	t.Cleanup(func() {
		_, _ = s.Shutdown(context.Background())
		s.closeProxies()
	})
	if started, _ := s.do(ctx, "start", nil); started.Error != "" || !started.Running {
		t.Fatalf("start answers %+v", started)
	}
	select {
	case <-got:
	case <-ctx.Done():
		t.Fatal("no publish crossed the proxy")
	}
	taken, _ := s.do(ctx, "take-requests", nil)
	if taken.Error != "" || len(taken.Requests) != 1 || taken.Requests[0].Subject != "$KV.envoy_fanout.owner.0" {
		t.Errorf("take-requests answers %s, want the publish the program made at its start", workloadRaw(taken))
	}
}

// A replica's supervisor puts a delay proxy between its program and each NATS server that its
// proxy file names, started with the program's first start at the file's round trip; the program
// dials the proxy's address. take-all-requests answers each publish the proxies kept, the one still
// awaiting its answer too, each naming its server, in the order they were read.
func TestAReplicaSupervisorRelaysItsProgramThroughDelayProxies(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = target.Close() })
	got := make(chan string, 4)
	go func() {
		conn, err := target.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		lines := bufio.NewReader(conn)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			got <- strings.TrimSpace(line)
			if strings.HasPrefix(line, "PUB ") {
				_, _ = lines.ReadString('\n')
			}
		}
	}()
	dir := t.TempDir()
	proxyListen := freeLoopbackAddr(t)
	writeTestFiles(t, dir, map[string][]byte{
		"env":        []byte(`{}`),
		"proxy.json": []byte(`{"round_trip_ms":40,"record":true,"routes":[{"server":"nats-0","listen":"` + proxyListen + `","target":"` + target.Addr().String() + `"}]}`),
	})
	// The program connects to the proxy and publishes once the trigger file exists.
	trigger := filepath.Join(dir, "trigger")
	program := `while [ ! -e ` + trigger + ` ]; do sleep 0.02; done; ` +
		`exec 3<>/dev/tcp/` + strings.Replace(proxyListen, ":", "/", 1) + `; printf 'PUB $JS.API.STREAM.INFO.ENVOY_MAILBOXES _INBOX.r.1 0\r\n\r\n' >&3; sleep 30`
	out := &nodeTestOutput{}
	s := &NodeSupervisor{Args: []string{"/bin/bash", "-c", program}, EnvFile: filepath.Join(dir, "env"), ProxyFile: filepath.Join(dir, "proxy.json"),
		Stdout: out, Stderr: out, Grace: time.Second}
	t.Cleanup(func() {
		_, _ = s.Shutdown(context.Background())
		s.closeProxies()
	})
	request := func(command string) nodeAnswer {
		t.Helper()
		a, _ := s.do(ctx, command, nil)
		return a
	}
	if started := request("start"); started.Error != "" || !started.Running {
		t.Fatalf("start answers %+v", started)
	}
	sent := time.Now()
	if err := os.WriteFile(trigger, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-got:
		if line != "PUB $JS.API.STREAM.INFO.ENVOY_MAILBOXES _INBOX.r.1 0" {
			t.Errorf("the server read %q", line)
		}
		if took := time.Since(sent); took < 20*time.Millisecond {
			t.Errorf("the publish crossed in %s, want at least half of the 40ms round trip", took)
		}
	case <-ctx.Done():
		t.Fatal("no publish crossed the proxy")
	}
	taken := request("take-all-requests")
	if taken.Error != "" || len(taken.Requests) != 1 || taken.Requests[0].Server != "nats-0" ||
		taken.Requests[0].Subject != "$JS.API.STREAM.INFO.ENVOY_MAILBOXES" || taken.Requests[0].ReadAt.Before(sent.Add(-time.Second)) {
		t.Errorf("take-requests answers %s, want the one publish through nats-0's proxy", workloadRaw(taken))
	}
	if again := request("take-all-requests"); again.Error != "" || len(again.Requests) != 0 {
		t.Errorf("a second take answers %s, want nothing kept but what the first took", workloadRaw(again))
	}
}

// freeLoopbackAddr is a loopback address with a port no listener held a moment ago.
func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}
