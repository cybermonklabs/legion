package envoyload

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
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

// nodeHTTPRequest posts command, with body where it is not nil, to the control of url and reads
// the answer.
func nodeHTTPRequest(t *testing.T, url, command string, body []byte) nodeAnswer {
	t.Helper()
	resp, err := http.Post(url+"/"+command, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var answer nodeAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("%s answers %d %q: %v", command, resp.StatusCode, raw, err)
	}
	if answer.Command != command {
		t.Fatalf("%s answers command %q", command, answer.Command)
	}
	return answer
}

// A NATS server in a pod of its own is controlled over its supervisor's HTTP port, with the same
// commands and answers as through a control directory: a files request writes the driver's config
// and auth files under the supervisor's files directory, mode 0600, and refuses a path that leaves
// it; the server starts on a restart with the files written; reload signals it, read-cgroup reads
// its container, kill ends it; and stop-supervisor ends the control after answering.
func TestANodeSupervisorServesItsCommandsOverHTTP(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cgroup := t.TempDir()
	writeTestFiles(t, cgroup, map[string][]byte{
		"memory.current": capturedBytes(t, "node/memory.current"),
		"memory.stat":    capturedBytes(t, "node/memory.stat"),
		"memory.max":     []byte("34359738368\n"),
		"cpu.max":        []byte("500000 100000\n"),
		"cpu.stat":       []byte("usage_usec 900\n"),
	})
	files := t.TempDir()
	out := &nodeTestOutput{}
	s := &NodeSupervisor{Args: []string{"/bin/sh", "-c", `echo "config $(cat ` + filepath.Join(files, "nats-0.conf") + `)"; ` + nodeStandIn},
		Stdout: out, Stderr: out, Grace: 10 * time.Second, CgroupDir: cgroup, FilesDir: files}
	t.Cleanup(func() { _, _ = s.Shutdown(context.Background()) })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- s.serveHTTP(ctx, listener) }()
	url := "http://" + listener.Addr().String()

	if idle := nodeHTTPRequest(t, url, "status", nil); idle.Error != "" || idle.Running {
		t.Errorf("status before any start answers %+v, want no server running", idle)
	}
	written := nodeHTTPRequest(t, url, "files", []byte(`{"files":{"nats-0.conf":"port: 4222","auth/users.conf":"users: []"}}`))
	if written.Error != "" {
		t.Fatalf("files answers %+v", written)
	}
	for name, want := range map[string]string{"nats-0.conf": "port: 4222", "auth/users.conf": "users: []"} {
		info, err := os.Stat(filepath.Join(files, name))
		data, readErr := os.ReadFile(filepath.Join(files, name))
		if err != nil || readErr != nil || string(data) != want || info.Mode().Perm() != 0o600 {
			t.Errorf("%s holds %q (%v, %v), want %q at mode 0600", name, data, err, readErr, want)
		}
	}
	for _, escape := range []string{`{"files":{"../outside.conf":"x"}}`, `{"files":{"/etc/outside.conf":"x"}}`, `not json`} {
		if refused := nodeHTTPRequest(t, url, "files", []byte(escape)); refused.Error == "" {
			t.Errorf("files %s answers %+v, want a refusal", escape, refused)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(files), "outside.conf")); err == nil {
		t.Error("a files request wrote outside the files directory")
	}

	started := nodeHTTPRequest(t, url, "restart", nil)
	if started.Error != "" || !started.Running || started.PID == 0 {
		t.Fatalf("restart answers %+v, want the server running", started)
	}
	testwait.Eventually(t, "the server to read its config", func() bool { return out.lines("config port: 4222") == 1 })
	testwait.Eventually(t, "the server to start", func() bool { return out.lines("ready") == 1 })
	if reloaded := nodeHTTPRequest(t, url, "reload", nil); reloaded.Error != "" {
		t.Fatalf("reload answers %+v", reloaded)
	}
	testwait.Eventually(t, "the server to see SIGHUP", func() bool { return out.lines("hup") == 1 })
	read := nodeHTTPRequest(t, url, "read-cgroup", nil)
	if c := read.Cgroup; read.Error != "" || read.Proc == nil || c == nil || c.MemoryMax == nil || *c.MemoryMax != "34359738368" ||
		c.CPUMax == nil || c.CPUMax.QuotaUsec == nil || *c.CPUMax.QuotaUsec != 500000 {
		t.Errorf("read-cgroup answers %s, want the container's 32 GiB and 5 CPUs and the server's proc", workloadRaw(read))
	}
	killed := nodeHTTPRequest(t, url, "kill", nil)
	if killed.Error != "" || killed.Running || killed.Exit == nil || killed.Exit.Signal == nil || *killed.Exit.Signal != syscall.SIGKILL.String() {
		t.Errorf("kill answers %s, want the server killed by SIGKILL", workloadRaw(killed))
	}
	if unknown := nodeHTTPRequest(t, url, "explode", nil); unknown.Error == "" {
		t.Errorf("an unknown command answers %+v, want a refusal", unknown)
	}
	if end := nodeHTTPRequest(t, url, "stop-supervisor", nil); end.Error != "" {
		t.Errorf("stop-supervisor answers %+v", end)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("the control ended with %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the control did not end after stop-supervisor")
	}
}

// A replica's supervisor puts a delay proxy between its program and each NATS server that its
// proxy file names, started with the program's first start at the file's round trip; the program
// dials the proxy's address. A record-requests request starts keeping each publish through every
// proxy, and take-requests answers them, each naming its server, in the order they were read.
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
		"proxy.json": []byte(`{"round_trip_ms":40,"routes":[{"server":"nats-0","listen":"` + proxyListen + `","target":"` + target.Addr().String() + `"}]}`),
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
	if recording := request("record-requests"); recording.Error != "" {
		t.Fatalf("record-requests answers %+v", recording)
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
	taken := request("take-requests")
	if taken.Error != "" || len(taken.Requests) != 1 || taken.Requests[0].Server != "nats-0" ||
		taken.Requests[0].Subject != "$JS.API.STREAM.INFO.ENVOY_MAILBOXES" || taken.Requests[0].ReadAt.Before(sent.Add(-time.Second)) {
		t.Errorf("take-requests answers %s, want the one publish through nats-0's proxy", workloadRaw(taken))
	}
	if again := request("take-requests"); again.Error != "" || len(again.Requests) != 0 {
		t.Errorf("a second take answers %s, want nothing kept after the first", workloadRaw(again))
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
