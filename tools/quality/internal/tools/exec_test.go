package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCommandReturnsItsOutputsAndExitStatus(t *testing.T) {
	out, err := command(context.Background(), t.TempDir(), nil, "sh", "-c", "echo out; echo err >&2; exit 3")
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Stdout) != "out\n" || string(out.Stderr) != "err\n" || out.Exit != 3 {
		t.Fatalf("command = %q, %q, exit %d; want out, err, exit 3", out.Stdout, out.Stderr, out.Exit)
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

func TestLastLinesKeepsTheTail(t *testing.T) {
	if got := lastLines([]byte("a\nb\nc\nd\n"), 2); got != "c\nd" {
		t.Fatalf("lastLines = %q, want c\\nd", got)
	}
	if got := lastLines([]byte("a\n"), 20); got != "a" {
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
