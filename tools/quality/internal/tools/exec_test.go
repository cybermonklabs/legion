package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	if got := lastLines([]byte("a\nb\nc\nd\n"), 2); got != "c\nd" {
		t.Fatalf("lastLines = %q, want c\\nd", got)
	}
	if got := lastLines([]byte("a\n"), 20); got != "a" {
		t.Fatalf("lastLines = %q, want a", got)
	}
}

// requireTools skips an integration test unless QUALITY_REQUIRE_TOOLS=1, and on GitHub Actions
// (GITHUB_ACTIONS is "true") fails it instead: there lint's step "Test each tool of the quality
// report against the real program at its pin" sets it and runs these tests, and every other step
// leaves them out by name (QUALITY_TOOLS_TESTS in .github/scripts/ci_job_reads.py), so a skip
// would hide the one run that counts. With QUALITY_REQUIRE_TOOLS=1 it fails the test naming each
// program of programs that is not on PATH.
func requireTools(t *testing.T, programs ...string) {
	t.Helper()
	if os.Getenv("QUALITY_REQUIRE_TOOLS") != "1" {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(`an integration test on GitHub Actions without QUALITY_REQUIRE_TOOLS=1: lint's step "Test each tool of the quality report against the real program at its pin" sets it and runs this test, and every other step leaves it out by name (QUALITY_TOOLS_TESTS in .github/scripts/ci_job_reads.py)`)
		}
		t.Skip("an integration test: set QUALITY_REQUIRE_TOOLS=1 to run it against the real tools")
	}
	for _, p := range programs {
		if !onPath(p) {
			t.Fatalf("QUALITY_REQUIRE_TOOLS=1 and %s is not on PATH", p)
		}
	}
}
