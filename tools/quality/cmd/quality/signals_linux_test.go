//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/processtest"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestQualityCLISessionHelper(t *testing.T) {
	processtest.Helper(t)
}

// qualityBinary is the built quality CLI the hangup case runs. Under Bazel it is the :quality
// runfile: quality_test's data holds :quality, and its env names the runfile's rlocationpath
// (QUALITY_TEST_BINARY_RUNFILE), which is under $TEST_SRCDIR. Under go test, QUALITY_TEST_BINARY
// names a built CLI by its absolute path, and it wins under Bazel too. With neither the case
// skips and says how to run it.
func qualityBinary(t *testing.T) string {
	t.Helper()
	if binary := os.Getenv("QUALITY_TEST_BINARY"); binary != "" {
		if !filepath.IsAbs(binary) {
			t.Fatalf("QUALITY_TEST_BINARY must be absolute, not %q", binary)
		}
		return binary
	}
	runfile, srcdir := os.Getenv("QUALITY_TEST_BINARY_RUNFILE"), os.Getenv("TEST_SRCDIR")
	if runfile == "" || srcdir == "" {
		t.Skip("the built-CLI hangup case needs a built quality CLI: run `bazel test //tools/quality/cmd/quality:quality_test`, " +
			"or, from the repository root, `go build -o <dir>/quality ./tools/quality/cmd/quality` and set QUALITY_TEST_BINARY to that absolute path")
	}
	binary, err := filepath.Abs(filepath.Join(srcdir, filepath.FromSlash(runfile)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(binary); err != nil {
		t.Fatalf("the quality runfile: %v", err)
	}
	return binary
}

// The built quality CLI, given a hangup, stops its tool's whole session and names the hangup in
// its report. This case builds nothing and never runs Docker; the owned native ShellCheck
// fixture declares its PIDs.
func TestQualityCLIHangupStopsItsSession(t *testing.T) {
	binary := qualityBinary(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	fixture := processtest.New(t)
	repo := testgit.Init(t, map[string]string{
		".gitattributes": ".gitattributes quality-class=config\n*.sh quality-class=shell\n",
		"a.sh":           "echo base\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{"a.sh": "echo head\n"}, nil, "head")
	bin := t.TempDir()
	for name, target := range map[string]string{"git": realGit, "sh": "/bin/sh"} {
		if err := os.Symlink(target, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	var quoted []string
	for _, arg := range append([]string{exe}, fixture.Args("TestQualityCLISessionHelper", "group")...) {
		quoted = append(quoted, "'"+strings.ReplaceAll(arg, "'", "'\"'\"'")+"'")
	}
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then printf 'version: 0.11.0\\n'; exit 0; fi\nexec " + strings.Join(quoted, " ") + "\n"
	if err := os.WriteFile(filepath.Join(bin, "shellcheck"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out := t.TempDir()
	stdout, err := os.Create(filepath.Join(t.TempDir(), "cli.stdout"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdout.Close() })
	stderr, err := os.Create(filepath.Join(t.TempDir(), "cli.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stderr.Close() })
	cmd := exec.CommandContext(ctx, binary, "report", "--repo", repo, "--base", base, "--head", head, "--out", out)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "PATH="+bin, "QUALITY_CACHE="+t.TempDir(), "GITHUB_ACTIONS=")
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		fixture.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("built CLI did not exit after owned-fixture cleanup")
		}
		for _, path := range []string{stdout.Name(), stderr.Name(), filepath.Join(out, "report.json"), filepath.Join(out, "summary.md")} {
			data, err := os.ReadFile(path)
			t.Logf("built CLI capture %s (%v):\n%s", path, err, data)
		}
	})
	parent, child := fixture.Wait(t)
	t.Logf("CLI pid %d; owned tool parent %+v; owned same-session other-group child %+v", cmd.Process.Pid, parent, child)
	if parent.Session == cmd.Process.Pid || child.Session != parent.Session || child.Group == parent.Group {
		t.Fatalf("tool fixture was not isolated with a same-session other-group child: parent %+v, child %+v", parent, child)
	}
	started := time.Now()
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		var exit *exec.ExitError
		if !errors.As(waitErr, &exit) || exit.ExitCode() <= 0 {
			t.Fatalf("hangup CLI exit = %v, want a nonzero graceful exit", waitErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("hangup CLI did not finish within the cancellation allowance")
	}
	returned := time.Since(started)
	processtest.WaitExited(t, parent)
	processtest.WaitExited(t, child)
	t.Logf("hangup CLI exited after %v; declared tool session members absent after %v", returned, time.Since(started))
	data, err := os.ReadFile(filepath.Join(out, "report.json"))
	reason := "base: " + syscall.SIGHUP.String() + " signal received"
	if err != nil || !strings.Contains(string(data), reason) {
		t.Fatalf("hangup report did not name the hangup cause %q: %s (%v)", reason, data, err)
	}
}
