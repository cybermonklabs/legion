package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

func dockerTestImage(t *testing.T) string {
	t.Helper()
	image := os.Getenv("QUALITY_TEST_DOCKER_IMAGE")
	if image == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("the Docker target did not declare its fixture image")
		}
		t.Skip("run //tools/quality/internal/tools:tools_docker_test to supply the pinned fixture image")
	}
	return image
}

func TestIntegrationDockerMountReadsARootHoldingAColon(t *testing.T) {
	image := dockerTestImage(t)
	// Docker resolves a mount's source on the daemon's own host, and Bazel's sandbox gives the test
	// a /tmp of its own, where t.TempDir is, which that host's /tmp is not. TEST_TMPDIR, where Bazel
	// sets it, is a directory of the host's at the same path on both sides
	// (packages/dispatch/e2e/visual-run.sh), so the mounted roots go there.
	parent, err := os.MkdirTemp(os.Getenv("TEST_TMPDIR"), "quality-docker-mount-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	for _, name := range []string{"a:b,c", `a,b"c`} {
		root := filepath.Join(parent, name)
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		const want = "the file inside the selected mount\n"
		if err := os.WriteFile(filepath.Join(root, "fixture"), []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := dockerRun(context.Background(), root, "--pull=never", "--network=none", "--mount", DockerMount(root, "/repo"), image, "cat", "/repo/fixture")
		if err != nil {
			t.Fatal(err)
		}
		if res.Exit != 0 || string(res.Stdout) != want {
			t.Fatalf("Docker mount of %q: exit=%d stdout=%q stderr=%q", root, res.Exit, res.Stdout, res.Stderr)
		}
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

// The FIFO makes cancellation wait for the child's diagnostics, not an elapsed-time guess.
func canceledCommandAfterWriting(t *testing.T, script string) (string, error) {
	t.Helper()
	captures := t.TempDir()
	t.Setenv("TMPDIR", captures)
	dir := t.TempDir()
	fifo := filepath.Join(dir, "written")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	script += "; echo > written; exec sleep 30"
	ran := make(chan error, 1)
	go func() {
		_, err := command(ctx, dir, nil, "sh", "-c", script)
		ran <- err
	}()
	written := make(chan error, 1)
	go func() {
		_, err := os.ReadFile(fifo)
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-ran:
		t.Fatalf("command ended before the child wrote: %v", err)
	}
	cancel()
	err := <-ran
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if left, err := os.ReadDir(captures); err != nil || len(left) != 0 {
		t.Errorf("the capture directory holds %v (%v), want the capture files removed", left, err)
	}
	return dir, err
}

// requireEndedCommandText fails t unless the error of a command its context ended names the
// command run under sh with script, its directory and each of retained, and mentions standard
// output exactly when withStdout is set.
func requireEndedCommandText(t *testing.T, err error, script, dir string, withStdout bool, retained ...string) {
	t.Helper()
	sh, lookupErr := exec.LookPath("sh")
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}
	text := err.Error()
	for _, part := range append([]string{sh + " -c " + script, dir}, retained...) {
		if !strings.Contains(text, part) {
			t.Errorf("err = %q, want it to hold %q", text, part)
		}
	}
	if got := strings.Contains(text, "standard output"); got != withStdout {
		t.Errorf("err = %q names standard output: %v, want %v", text, got, withStdout)
	}
}

func TestCommandPastItsContextNamesItselfAndWhatItWrote(t *testing.T) {
	const script = `printf 'loading packages\nstill loading\n' >&2`
	dir, err := canceledCommandAfterWriting(t, script)
	requireEndedCommandText(t, err, script, dir, false, "loading packages\nstill loading")
}

func TestCommandPastItsContextKeepsStandardOutput(t *testing.T) {
	for _, c := range []struct {
		name, script string
		withStdout   bool
		retained     []string
	}{
		{"stdout only", `printf 'checking program\npartial diagnostic\n'`, true, []string{"checking program\npartial diagnostic"}},
		{"both streams", `printf 'first output\npartial output\n'; printf 'first error\npartial error\n' >&2`, true, []string{"first output\npartial output", "first error\npartial error"}},
		{"empty streams", `:`, false, nil},
		{"only trailing newlines", `printf '\n\n'`, false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, err := canceledCommandAfterWriting(t, c.script)
			requireEndedCommandText(t, err, c.script, dir, c.withStdout, c.retained...)
		})
	}
}

// TestCommandWhoseContextEndedBeforeItStartedSaysSo: a command whose context ended before it
// started never ran, so its error, still the context's, names it as a command that did not start.
func TestCommandWhoseContextEndedBeforeItStartedSaysSo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	_, err := command(ctx, dir, nil, "sleep", "5")
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "sleep 5 in "+dir+" did not start") {
		t.Fatalf("err = %v, want context.Canceled naming sleep 5 in %s as not started", err, dir)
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

func TestCaptureTailMatchesLastLines(t *testing.T) {
	for _, c := range []struct {
		name, text string
	}{
		{"empty", ""},
		{"one line", "diagnostic"},
		{"trailing newlines", "first\nsecond\nthird\n\n\n"},
		{"blank lines", "first\n\nsecond\n\nthird"},
		{"only newlines", strings.Repeat("\n", 10000)},
		{"CRLF", "first\r\nsecond\r\nthird\r\n"},
		{"large prefix", strings.Repeat("discarded\n", 100000) + strings.Repeat("diagnostic\n", 20)},
		{"large unterminated line", "discarded\n" + strings.Repeat("x", 1<<20)},
		{"large retained line", "discarded\n" + strings.Repeat("x", 1<<20) + "\nlast\n"},
		{"large trailing newline run", "first\nsecond\nthird" + strings.Repeat("\n", 1<<20)},
		{"newline before block boundary", "prefix\n" + strings.Repeat("x", 4096)},
		{"newline at block boundary", "prefix\n" + strings.Repeat("x", 4095)},
		{"newline after block boundary", "prefix\n" + strings.Repeat("x", 4094)},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "capture")
			if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := f.Close(); err != nil {
					t.Error(err)
				}
			})
			for _, n := range []int{1, 2, 20} {
				t.Run(fmt.Sprintf("%d lines", n), func(t *testing.T) {
					got, err := readCaptureTail(f, n)
					if err != nil {
						t.Fatal(err)
					}
					want := lastLines([]byte(c.text), n)
					if got != want {
						t.Fatalf("tail differs from lastLines: got %d bytes, want %d bytes", len(got), len(want))
					}
				})
			}
		})
	}
}

func TestCaptureTailPreservesTheWritePosition(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "capture")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := f.WriteString("first\nsecond\nthird\n"); err != nil {
		t.Fatal(err)
	}
	// A later write must still use this position after the diagnostic read.
	if _, err := f.Seek(2, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if tail, err := readCaptureTail(f, 2); err != nil || tail != "second\nthird" {
		t.Fatalf("tail = %q, %v, want second\\nthird", tail, err)
	}
	if _, err := f.WriteString("!"); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if string(text) != "fi!st\nsecond\nthird\n" {
		t.Fatalf("capture after the later write = %q, want its original position preserved", text)
	}
}

// requireTools skips an integration test unless QUALITY_REQUIRE_TOOLS=1, and there fails it
// naming each program of programs that is not on PATH.
func requireTools(t *testing.T, programs ...string) {
	t.Helper()
	if os.Getenv("QUALITY_REQUIRE_TOOLS") != "1" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("Bazel did not enable the declared quality-tool integrations")
		}
		t.Skip("an integration test: set QUALITY_REQUIRE_TOOLS=1 to run it against the real tools")
	}
	for _, p := range programs {
		if !onPath(p) {
			t.Fatalf("QUALITY_REQUIRE_TOOLS=1 and %s is not on PATH", p)
		}
	}
}

// The separate Docker suite covers the daemon boundary. Run the declared native
// binary here even on machines that also install a Docker client.
func requireNativeLint(t *testing.T, tool string) {
	t.Helper()
	requireTools(t, tool, "sh", "git")
	bin := t.TempDir()
	for _, name := range []string{tool, "sh", "git"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
}
