package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

func TestDockerMountKeepsAColonAndQuotesAComma(t *testing.T) {
	if got := DockerMount("/work/a:b", "/repo"); got != "type=bind,src=/work/a:b,dst=/repo" {
		t.Errorf("DockerMount of a path holding a colon = %q", got)
	}
	if got := DockerMount(`/work/a,b"c`, "/repo"); got != `type=bind,"src=/work/a,b""c",dst=/repo` {
		t.Errorf("DockerMount of a path holding a comma and a quote = %q", got)
	}
}

func TestIntegrationDockerMountReadsARootHoldingAColon(t *testing.T) {
	requireTools(t, "docker")
	root := filepath.Join(t.TempDir(), "a:b,c")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "x.sh"), []byte("#!/bin/sh\necho $1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := NewShellCheck().Run(context.Background(), run.Env{Temp: t.TempDir()}, run.Side{Name: "head", Root: root, Files: []string{"x.sh"}}, run.Plan{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 1 || res.Findings[0].Rule != "SC2086" || res.Findings[0].Path != "x.sh" {
		t.Fatalf("ShellCheck in a root holding a colon and a comma found %+v, want the one SC2086 of x.sh", res.Findings)
	}
}

func TestCommandReturnsItsOutputsAndExitStatus(t *testing.T) {
	out, err := command(context.Background(), t.TempDir(), nil, "sh", "-c", "echo out; echo err >&2; exit 3")
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Stdout) != "out\n" || string(out.Stderr) != "err\n" || out.Exit != 3 {
		t.Fatalf("command = %q, %q, exit %d; want out, err, exit 3", out.Stdout, out.Stderr, out.Exit)
	}
}

// TestCommandGivesTheChildRegularFiles: Bun drops what it has not yet flushed to a pipe when a
// script exits (tsc does, after printing its file list or diagnostics), so a pipe returned a
// silent prefix of tsc's output. A regular file takes every write synchronously.
func TestCommandGivesTheChildRegularFiles(t *testing.T) {
	out, err := command(context.Background(), t.TempDir(), nil, "sh", "-c", `for fd in 1 2; do if [ -f /proc/self/fd/$fd ]; then echo "$fd file" >&$fd; else echo "$fd pipe" >&$fd; fi; done`)
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Stdout) != "1 file\n" || string(out.Stderr) != "2 file\n" {
		t.Fatalf("the child's stdout and stderr are %q and %q, want regular files", out.Stdout, out.Stderr)
	}
}

func TestIntegrationCommandKeepsAllOfBunsOutputAtExit(t *testing.T) {
	requireTools(t, "bun")
	const n = 1 << 23
	for i := range 3 {
		out, err := command(context.Background(), t.TempDir(), nil, "bun", "-e", `process.stdout.write("x".repeat(8388608)); process.exit(0)`)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Stdout) != n {
			t.Fatalf("run %d: command kept %d of the %d bytes Bun wrote before it exited", i, len(out.Stdout), n)
		}
	}
}

func TestCommandThatCannotStartIsAnError(t *testing.T) {
	_, err := command(context.Background(), t.TempDir(), nil, "quality-no-such-program")
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("err = %v, want exec.ErrNotFound", err)
	}
}

func TestCommandPastItsContextIsTheContextsError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := command(ctx, t.TempDir(), nil, "sleep", "5")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestCommandAddsItsEnvironment(t *testing.T) {
	out, err := command(context.Background(), t.TempDir(), []string{"QUALITY_TEST_VALUE=seen"}, "sh", "-c", "echo $QUALITY_TEST_VALUE")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out.Stdout)) != "seen" {
		t.Fatalf("stdout %q, want seen", out.Stdout)
	}
}

// TestRatchetSemanticsAreUnchanged drives command through each part of its contract the
// ratchet's adapters read: a status is a result with its outputs exact, env is added to this
// process's environment, a program that is not there is an error, a context's end is the
// context's own error and ends every process the command started, and output written at exit
// is all read.
func TestRatchetSemanticsAreUnchanged(t *testing.T) {
	t.Run("an exit status is a result with its outputs exact", func(t *testing.T) {
		out, err := command(context.Background(), t.TempDir(), nil, "sh", "-c", `printf 'out\n  two'; printf 'err\n' >&2; exit 3`)
		if err != nil {
			t.Fatal(err)
		}
		if string(out.Stdout) != "out\n  two" || string(out.Stderr) != "err\n" || out.Exit != 3 {
			t.Fatalf("command = %q, %q, exit %d; want %q, %q, exit 3", out.Stdout, out.Stderr, out.Exit, "out\n  two", "err\n")
		}
	})
	t.Run("env is added to this process's environment", func(t *testing.T) {
		t.Setenv("QUALITY_RATCHET_PARENT", "inherited")
		t.Setenv("QUALITY_RATCHET_OVERRIDE", "parent")
		env := []string{"QUALITY_RATCHET_ADDED=added", "QUALITY_RATCHET_OVERRIDE=added"}
		out, err := command(context.Background(), t.TempDir(), env, "sh", "-c", `printf '%s %s %s' "$QUALITY_RATCHET_PARENT" "$QUALITY_RATCHET_ADDED" "$QUALITY_RATCHET_OVERRIDE"`)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := string(out.Stdout), "inherited added added"; got != want {
			t.Fatalf("the child saw %q, want %q", got, want)
		}
	})
	t.Run("the child's PWD names its directory", func(t *testing.T) {
		dir := t.TempDir()
		out, err := command(context.Background(), dir, nil, "printenv", "PWD")
		if err != nil {
			t.Fatal(err)
		}
		if got := string(out.Stdout); got != dir+"\n" {
			t.Fatalf("the child's PWD is %q, want %q", got, dir+"\n")
		}
	})
	t.Run("a missing program is an error", func(t *testing.T) {
		_, err := command(context.Background(), t.TempDir(), nil, "quality-no-such-program")
		if !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("err = %v, want exec.ErrNotFound", err)
		}
	})
	t.Run("a context deadline is the context's error and ends the whole process group", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := command(ctx, t.TempDir(), nil, "sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "sh", pidFile)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
		data, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatalf("the shell wrote no grandchild pid, so whether it ended is unknown: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Fatalf("grandchild pid %q: %v", data, err)
		}
		if !processEnds(t, pid, "sleep", 5*time.Second) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the grandchild sleep (pid %d) still runs 5s after its command's context ended", pid)
		}
	})
	t.Run("20,000 lines written right before exit are all read", func(t *testing.T) {
		out, err := command(context.Background(), t.TempDir(), nil, "sh", "-c", "seq 1 20000; seq 1 20000 >&2; exit 0")
		if err != nil {
			t.Fatal(err)
		}
		var want strings.Builder
		for i := 1; i <= 20000; i++ {
			fmt.Fprintf(&want, "%d\n", i)
		}
		if string(out.Stdout) != want.String() || string(out.Stderr) != want.String() {
			t.Fatalf("command kept %d and %d bytes of stdout and stderr, want %d of each", len(out.Stdout), len(out.Stderr), want.Len())
		}
	})
}

// processEnds reports whether the process pid running the program comm ends, or is a zombie
// awaiting its parent, within limit. A pid that no longer names comm is a process that ended, and
// so is one whose stat read fails with ESRCH: it ended between the file's open and its read.
func processEnds(t *testing.T, pid int, comm string, limit time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return true
		}
		if err != nil {
			t.Fatalf("read /proc/%d/stat: %v", pid, err)
		}
		stat := string(data)
		open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
		if open < 0 || end < open {
			t.Fatalf("/proc/%d/stat %q holds no (comm)", pid, stat)
		}
		state := strings.Fields(stat[end+1:])
		if stat[open+1:end] != comm || len(state) > 0 && (state[0] == "Z" || state[0] == "X") {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// integrationCache is the cache an integration test installs the real tools into: QUALITY_CACHE,
// else the report's own default (run.DefaultCache), which outlives the test, so the package's
// integration tests install each tool once and remove no install. A cache per test made each
// test install the npm tools again and spend minutes removing them, past go test's 10m limit.
func integrationCache(t *testing.T) string {
	t.Helper()
	if cache := run.DefaultCache(); cache != "" {
		return cache
	}
	return t.TempDir()
}

func TestLastLinesKeepsTheTail(t *testing.T) {
	if got := proc.LastLines("a\nb\nc\nd\n", 2); got != "c\nd" {
		t.Fatalf("lastLines = %q, want c\\nd", got)
	}
	if got := proc.LastLines("a\n", 20); got != "a" {
		t.Fatalf("lastLines = %q, want a", got)
	}
}

// requireTools skips an integration test unless QUALITY_REQUIRE_TOOLS=1, and there fails it
// naming each program of programs that is not on PATH.
func requireTools(t *testing.T, programs ...string) {
	t.Helper()
	if os.Getenv("QUALITY_REQUIRE_TOOLS") != "1" {
		t.Skip("an integration test: set QUALITY_REQUIRE_TOOLS=1 to run it against the real tools")
	}
	for _, p := range programs {
		if !onPath(p) {
			t.Fatalf("QUALITY_REQUIRE_TOOLS=1 and %s is not on PATH", p)
		}
	}
}
