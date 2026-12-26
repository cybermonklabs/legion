package checker

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestServerStopReadsNoCPUAfterAFailedWait(t *testing.T) {
	if os.Getenv("CHECKER_TEST_FAILED_WAIT") == "1" {
		signal.Ignore(syscall.SIGCHLD)
		retained := t.TempDir()
		s, err := Start(Command{Args: []string{"true"}, RetainDir: retained})
		if err != nil {
			t.Fatal(err)
		}
		cpu := s.Stop()
		var wait *os.SyscallError
		if cpu != nil || !errors.As(s.err, &wait) || !strings.HasPrefix(wait.Syscall, "wait") || s.Exit() != s.err.Error() {
			t.Fatalf("failed wait: cpu %v, wait error %v, exit %q", cpu, s.err, s.Exit())
		}
		events := serverLifecycle(t, serverRetentionDir(t, retained))
		end := events[len(events)-1]
		if end.Event != "end" || end.CPU != nil || end.Problem != s.err.Error() {
			t.Fatalf("failed wait lifecycle: %+v", events)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestServerStopReadsNoCPUAfterAFailedWait$", "-test.count=1")
	cmd.Env = append(os.Environ(), "CHECKER_TEST_FAILED_WAIT=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

func TestServerRetainsLiveOutputAcrossStop(t *testing.T) {
	listener, exe := captureHolder(t)
	retained := t.TempDir()
	s, err := Start(Command{
		Args:      []string{"sh", "-c", `printf 'before stop\n'; printf 'before stop stderr\n' >&2; "$1" -test.run='^TestCaptureOutputHolder$' & wait`, "sh", exe},
		RetainDir: retained,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	conn := acceptCaptureHolder(t, listener)
	defer conn.Close()
	dir := serverRetentionDir(t, retained)
	path := filepath.Join(dir, "stdout-stderr.raw")
	want := "before stop\nbefore stop stderr\n"
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want || s.Exited() || s.Tail() != "before stop stderr" {
		t.Fatalf("live output %q, %v; exited %t, tail %q", data, err, s.Exited(), s.Tail())
	}
	live := serverLifecycle(t, dir)
	if len(live) != 2 || live[0].Event != "requested" || live[1].Event != "start" ||
		live[1].ProcessPID != s.Pid() || live[1].ProcessGroup != s.Pid() || live[1].Started.IsZero() ||
		live[1].CPU != nil || live[1].Elapsed != nil {
		t.Fatalf("live lifecycle: %+v", live)
	}
	cpu := s.Stop()
	again := s.Stop()
	if cpu == nil || again == nil || *cpu != *again || !s.Exited() || s.Exit() != "signal: killed" || s.Tail() != "before stop stderr" {
		t.Fatalf("stopped server: cpu %v, repeated %v, exited %t, exit %q, tail %q", cpu, again, s.Exited(), s.Exit(), s.Tail())
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("server descendant did not end: %d, %v", n, err)
	}
	data, err = os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("retained stopped output: %q, %v", data, err)
	}
	events := serverLifecycle(t, dir)
	if len(events) != 4 || events[2].Event != "cancel" || events[2].ProcessPID != s.Pid() ||
		events[2].Problem != "" || events[3].Event != "end" ||
		!events[3].Started.Equal(live[1].Started) || events[3].Elapsed == nil ||
		events[3].CPU == nil || *events[3].CPU != *cpu || events[3].Code != -1 {
		t.Fatalf("stopped lifecycle: %+v", events)
	}
}

func TestServerRetainsExitWithoutStopAndRawInvalidOutput(t *testing.T) {
	retained := t.TempDir()
	s, err := Start(Command{Args: []string{"sh", "-c", `printf '\377'; exit 7`}, RetainDir: retained})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("server did not exit")
	}
	dir := serverRetentionDir(t, retained)
	data, err := os.ReadFile(filepath.Join(dir, "stdout-stderr.raw"))
	if err != nil || string(data) != "\xff" || s.Exit() != "exit status 7" || s.Tail() != "checker output is not UTF-8" {
		t.Fatalf("exited server: output %q, %v; exit %q, tail %q", data, err, s.Exit(), s.Tail())
	}
	cpu := s.Stop()
	events := serverLifecycle(t, dir)
	if len(events) != 3 || events[0].Event != "requested" || events[1].Event != "start" || events[2].Event != "end" ||
		events[2].Code != 7 || events[2].Problem != "" || events[2].CPU == nil || cpu == nil ||
		*events[2].CPU != *cpu || events[2].Elapsed == nil {
		t.Fatalf("exit lifecycle: %+v, CPU %v", events, cpu)
	}
}

func TestServerRetainsACommandThatCannotStart(t *testing.T) {
	for _, failure := range []string{"exec", "lookup"} {
		t.Run(failure, func(t *testing.T) {
			retained, root := t.TempDir(), t.TempDir()
			command := Command{
				Args: []string{filepath.Join(root, "missing")}, RetainDir: retained, SourceRoot: root, Model: "fixture",
				Env: Env{"PATH": root, "RETAIN_TEST_SECRET": "not retained"},
			}
			if failure == "lookup" {
				command.Args[0] = "missing-server-retention-command"
			}
			s, err := Start(command)
			if s != nil || err == nil {
				t.Fatalf("failed start: %v, %v", s, err)
			}
			dir := serverRetentionDir(t, retained)
			data, readErr := os.ReadFile(filepath.Join(dir, "command.json"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			var got Command
			if err := json.Unmarshal(data, &got); err != nil || len(got.Args) != 1 || got.Args[0] != command.Args[0] ||
				got.SourceRoot != root || got.Model != "fixture" || got.Env != nil || strings.Contains(string(data), "not retained") {
				t.Fatalf("requested command: %+v, %v; %s", got, err, data)
			}
			events := serverLifecycle(t, dir)
			if len(events) != 2 || events[0].Event != "requested" || events[1].Event != "end" ||
				events[1].Problem == "" || events[1].Code != -1 {
				t.Fatalf("unstarted lifecycle: %+v", events)
			}
			for _, event := range events {
				if !event.Started.IsZero() || event.CPU != nil || event.Elapsed != nil || event.ProcessPID != 0 || event.ProcessGroup != 0 {
					t.Fatalf("fabricated start: %+v", event)
				}
			}
		})
	}
}

func TestServerRetentionParent(t *testing.T) {
	retained := os.Getenv("LEGION_CHECKER_TEST_RETAIN_DIR")
	if retained == "" {
		return
	}
	ctx, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]int{"pid": os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(retained, "parent.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(retained, "server-started")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatal(err)
	}
	env := Environment()
	delete(env, "TESTBRIDGE_TEST_ONLY")
	delete(env, "LEGION_CHECKER_TEST_RETAIN_DIR")
	s, err := Start(Command{
		Args:      []string{"sh", "-c", `read -r ready < "$2"; printf 'parent-before-cancel\n'; printf 'parent-before-cancel-stderr\n' >&2; "$1" -test.run='^TestCaptureRetentionDescendant$' & wait`, "sh", exe, gate},
		RetainDir: retained, Env: env,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	if err := os.WriteFile(gate, []byte("ready\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	<-ctx.Done()
	cpu := s.Stop()
	if err := json.NewEncoder(os.Stdout).Encode(cpu); err != nil {
		t.Fatal(err)
	}
}

type serverEvent struct {
	Event                    string
	ProcessPID, ProcessGroup int
	Output
}

func serverRetentionDir(t *testing.T, retained string) string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(retained, "checker-*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("retained server commands: %v, %v", dirs, err)
	}
	return dirs[0]
}

func serverLifecycle(t *testing.T, dir string) []serverEvent {
	t.Helper()
	file, err := os.Open(filepath.Join(dir, "lifecycle.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var events []serverEvent
	decoder := json.NewDecoder(file)
	for {
		var event serverEvent
		if err := decoder.Decode(&event); err == io.EOF {
			return events
		} else if err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
}
