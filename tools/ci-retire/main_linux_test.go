//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/sjawhar/envoy/testwait"
)

func TestMain(m *testing.M) {
	if role := os.Getenv("CI_RETIRE_FIXTURE_ROLE"); role != "" {
		if role == "cli" {
			os.Unsetenv("CI_RETIRE_FIXTURE_ROLE")
			os.Exit(runCLI(os.Args[1:]))
		}
		if role == "settle-cli" {
			procDir := os.Getenv("CI_RETIRE_SETTLE_PROC")
			os.Unsetenv("CI_RETIRE_FIXTURE_ROLE")
			os.Unsetenv("CI_RETIRE_SETTLE_PROC")
			taskDir := filepath.Join(procDir, strconv.Itoa(os.Getpid()), "task", "1")
			if err := os.MkdirAll(taskDir, 0700); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(89)
			}
			if err := os.WriteFile(filepath.Join(taskDir, "children"), nil, 0600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(88)
			}
			if err := os.WriteFile(filepath.Join(procDir, "cli.pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(87)
			}
			delivered := make(chan os.Signal, 1)
			signal.Notify(delivered, syscall.SIGINT, syscall.SIGTERM)
			go func() {
				incoming := <-delivered
				deadline := time.NewTimer(2 * time.Second)
				defer deadline.Stop()
				ticker := time.NewTicker(time.Millisecond)
				defer ticker.Stop()
				for cancellationStatus() != 128+int(incoming.(syscall.Signal)) {
					select {
					case <-ticker.C:
					case <-deadline.C:
						return
					}
				}
				_ = os.WriteFile(filepath.Join(procDir, "signal-delivered"), []byte("delivered"), 0600)
			}()
			sessionProcRoot = procDir
			os.Exit(runCLI(os.Args[1:]))
		}
		os.Exit(fixtureProcess(role))
	}
	for _, item := range os.Environ() {
		name, _, _ := strings.Cut(item, "=")
		if name != "LEGION_DEADLINE_END" && name != "LEGION_DEADLINE_BUDGET" && (strings.HasPrefix(name, "LEGION_") || strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "JJ_") || strings.HasPrefix(name, "GH_") || strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "OMP_") || strings.HasPrefix(name, "SSH_")) {
			os.Unsetenv(name)
		}
	}
	var paths []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		resolved, _ := filepath.EvalSymlinks(filepath.Join(dir, "git"))
		if resolved != "/opt/legion/bin/git" {
			paths = append(paths, dir)
		}
	}
	os.Setenv("PATH", strings.Join(paths, string(os.PathListSeparator)))
	os.Setenv("GIT_ALLOW_PROTOCOL", "file")
	os.Exit(testwait.Run(m))
}

type fixture struct {
	t                                                                                              *testing.T
	root, repository, scratch, workspace, output, protected, selected, complete, head, binary, raw string
	env                                                                                            []string
}

type recordedCall struct {
	Directory string
	Args      []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	binary := os.Getenv("CI_RETIRE_BINARY")
	if binary == "" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		binary = exe
	}
	if !filepath.IsAbs(binary) {
		if absolute, err := filepath.Abs(binary); err == nil {
			if _, err := os.Stat(absolute); err == nil {
				binary = absolute
			}
		}
		if !filepath.IsAbs(binary) {
			binary = filepath.Join(os.Getenv("TEST_SRCDIR"), binary)
		}
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("production retirement helper is missing: %s (%v)", binary, err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, root: root, binary: binary}
	if os.Getenv("CI_RETIRE_BINARY") == "" {
		f.binary = filepath.Join(root, "ci-retire")
		f.write(f.binary, "#!/bin/sh\nCI_RETIRE_FIXTURE_ROLE=cli exec "+shellQuote(binary)+" \"$@\"\n")
		if err := os.Chmod(f.binary, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.repository = filepath.Join(root, "repository")
	f.scratch = filepath.Join(root, "scratch")
	f.workspace = filepath.Join(f.scratch, "source")
	f.output = filepath.Join(root, "raw-output")
	f.protected = filepath.Join(root, "protected")
	f.selected = filepath.Join(root, "selected")
	f.complete = filepath.Join(root, "complete")
	for _, dir := range []string{f.repository, f.scratch, f.protected, filepath.Join(root, "home")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.env = append(os.Environ(), "HOME="+filepath.Join(root, "home"), "XDG_CONFIG_HOME="+filepath.Join(root, "home", "config"), "XDG_STATE_HOME="+filepath.Join(root, "home", "state"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=file", "GOROOT=", "GOCACHE=", "GOMODCACHE=", "GOPATH=", "CI_RETIRE_FIXTURE_ROOT="+root, "CI_RETIRE_FIXTURE_OUTPUT="+f.output, "CI_RETIRE="+f.binary, "GITHUB_WORKSPACE="+f.repository, "CI_RETIRE_FIXTURE_WORKSPACE="+f.workspace)
	f.git("init", "--quiet", "--template=")
	f.write(filepath.Join(f.repository, "MODULE.bazel"), "module(name = \"fixture\")\n")
	f.write(filepath.Join(f.repository, "leaf"), "owned\n")
	f.git("add", ".")
	f.git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--quiet", "-m", "fixture")
	f.head = f.git("rev-parse", "HEAD")
	f.git("worktree", "add", "--quiet", "--detach", f.workspace, f.head)
	f.write(filepath.Join(f.protected, "reader"), "protected\n")
	f.write(f.selected, "//:leaf\n")
	f.write(f.complete, f.head+"\n")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.raw = filepath.Join(root, "raw-bazel")
	f.write(f.raw, "#!/bin/sh\nCI_RETIRE_FIXTURE_ROLE=bazel exec "+shellQuote(exe)+" \"$@\"\n")
	if err := os.Chmod(f.raw, 0700); err != nil {
		t.Fatal(err)
	}
	f.env = append(f.env, "LEGION_INVENTORY_BAZEL="+f.raw, "LEGION_TARGET_BAZEL="+f.raw)
	t.Cleanup(func() {
		for _, name := range []string{"server.pid", "reader.pid", "leader.pid", "info.pid", "initial-git.pid"} {
			data, err := os.ReadFile(filepath.Join(root, name))
			if err == nil {
				pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
				if pid > 1 {
					environment, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
					if bytes.Contains(environment, []byte("CI_RETIRE_FIXTURE_ROOT="+root+"\x00")) {
						syscall.Kill(pid, syscall.SIGKILL)
					}
				}
			}
		}
	})
	return f
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }

func (f *fixture) write(path, body string) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = f.repository, f.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *fixture) command(kind, body string, env ...string) *exec.Cmd {
	f.t.Helper()
	script := filepath.Join(f.root, "work.sh")
	f.write(script, "set -e\n"+body+"\n")
	args := []string{"run", "--kind", kind, "--repository", f.repository, "--scratch", f.scratch, "--workspace", f.workspace, "--head", f.head, "--bazel", f.raw, "--protect", f.protected, "--protect", f.selected, "--protect", f.complete}
	if kind == "selector" {
		args = append(args, "--output", f.output)
	}
	args = append(args, "--", "bash", script)
	cmd := exec.Command(f.binary, args...)
	cmd.Dir = f.workspace
	cmd.Env = append(append([]string{}, f.env...), env...)
	return cmd
}

func (f *fixture) run(kind, body string, env ...string) (int, string) {
	f.t.Helper()
	out, err := f.command(kind, body, env...).CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), string(out)
	}
	f.t.Fatal(err)
	return -1, string(out)
}

func (f *fixture) calls() []recordedCall {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.root, "calls.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	var calls []recordedCall
	for _, row := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		var call recordedCall
		if err := json.Unmarshal(row, &call); err != nil {
			f.t.Fatal(err)
		}
		calls = append(calls, call)
	}
	return calls
}

func (f *fixture) retired() {
	f.t.Helper()
	for _, path := range []string{f.workspace, f.scratch, f.output} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			f.t.Errorf("owned root retained: %s (%v)", path, err)
		}
	}
	for path, want := range map[string]string{filepath.Join(f.protected, "reader"): "protected\n", f.selected: "//:leaf\n", f.complete: f.head + "\n"} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			f.t.Errorf("protected reader %s = %q (%v)", path, got, err)
		}
	}
	if strings.Contains(f.git("worktree", "list", "--porcelain"), f.workspace) {
		f.t.Error("owned worktree remains registered")
	}
}

func (f *fixture) refused(status int, output string) {
	f.t.Helper()
	if status == 0 {
		f.t.Fatalf("unsafe cleanup succeeded: %s", output)
	}
	for _, path := range []string{f.workspace, f.scratch} {
		if _, err := os.Lstat(path); err != nil {
			f.t.Errorf("refusal removed %s: %v", path, err)
		}
	}
	for _, call := range f.calls() {
		for _, arg := range call.Args {
			if arg == "clean" {
				f.t.Errorf("refusal reached expunge: %+v", call)
			}
		}
	}
}

const rawQuery = `"$CI_RETIRE" bazel -- query //...`

func TestOwnedSuccess(t *testing.T) {
	f := newFixture(t)
	status, output := f.run("inventory", rawQuery)
	if status != 0 {
		t.Fatalf("status %d: %s", status, output)
	}
	f.retired()
	var clean []recordedCall
	for _, call := range f.calls() {
		for _, arg := range call.Args {
			if arg == "clean" {
				clean = append(clean, call)
			}
		}
	}
	if len(clean) != 1 || clean[0].Directory != f.workspace || strings.Join(clean[0].Args, " ") != "--output_base="+f.output+" clean --expunge" {
		t.Fatalf("wrong exact-base expunge: %+v", clean)
	}
}

func TestCleanupStatusPrecedence(t *testing.T) {
	for _, work := range []int{0, 17, 124} {
		t.Run(strconv.Itoa(work), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			status, output := f.run("inventory", rawQuery+"\nexit "+strconv.Itoa(work), "CI_RETIRE_FIXTURE_CLEAN_STATUS=19")
			want := work
			if want == 0 {
				want = 19
			}
			if status != want || !strings.Contains(output, "failed with status 19") {
				t.Fatalf("status %d want %d: %s", status, want, output)
			}
			if _, err := os.Stat(f.workspace); err != nil {
				t.Fatal("failed expunge removed source", err)
			}
			if _, err := os.Stat(f.output); err != nil {
				t.Fatal("failed expunge removed output", err)
			}
		})
	}
}

func TestUnusedAndAttemptedAreDistinct(t *testing.T) {
	t.Run("unused", func(t *testing.T) {
		f := newFixture(t)
		status, output := f.run("inventory", ":")
		if status != 0 {
			t.Fatalf("status %d: %s", status, output)
		}
		f.retired()
		if len(f.calls()) != 0 {
			t.Fatal("UNUSED invoked raw Bazel", f.calls())
		}
	})
	t.Run("failed attempt", func(t *testing.T) {
		f := newFixture(t)
		f.refused(f.run("inventory", rawQuery+" || :", "CI_RETIRE_FIXTURE_QUERY_STATUS=23"))
	})
	t.Run("missing state", func(t *testing.T) {
		f := newFixture(t)
		f.refused(f.run("inventory", `rm -- "$LEGION_RETIRE_STATE"`))
	})
}

func TestOriginalRefusalCannotBeRepaired(t *testing.T) {
	for _, mode := range []string{"missing-marker", "wrong-marker", "bad-info", "materialized-escape", "materialized-missing", "wrong-server", "dead-server", "metadata-symlink"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.refused(f.run("inventory", rawQuery+" || :\nunset CI_RETIRE_FIXTURE_MODE\n"+rawQuery+" || :", "CI_RETIRE_FIXTURE_MODE="+mode))
		})
	}
}

func TestMaterializedSourceAssociation(t *testing.T) {
	f := newFixture(t)
	status, output := f.run("inventory", rawQuery, "CI_RETIRE_FIXTURE_MODE=materialized")
	if status != 0 {
		t.Fatalf("status %d: %s", status, output)
	}
	f.retired()
}

func TestMetadataIdentityAndProtection(t *testing.T) {
	for _, part := range []string{"output", "server", "scratch"} {
		t.Run("ancestor "+part, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			path := f.output
			if part == "server" {
				path = filepath.Join(f.output, "server")
			}
			if part == "scratch" {
				path = f.scratch
			}
			moved := filepath.Join(f.root, "moved")
			f.refused(f.run("inventory", rawQuery+"\nmv -- "+shellQuote(path)+" "+shellQuote(moved)+"\nln -s -- "+shellQuote(moved)+" "+shellQuote(path)))
		})
	}
	t.Run("protected overlap", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.refused(f.run("inventory", rawQuery, "CI_RETIRE_FIXTURE_OUTPUT="+filepath.Join(f.protected, "output")))
	})
	t.Run("resolved protected alias", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		alias := filepath.Join(f.root, "sdk")
		if err := os.Symlink(f.output, alias); err != nil {
			t.Fatal(err)
		}
		f.refused(f.run("inventory", rawQuery, "GOROOT="+alias))
	})
	t.Run("changed HEAD", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.refused(f.run("inventory", rawQuery+"\ngit -c user.name=Test -c user.email=test@example.com commit --allow-empty --quiet -m changed"))
	})
	t.Run("locked worktree", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.git("worktree", "lock", f.workspace)
		f.refused(f.run("inventory", rawQuery))
	})
}

func TestSelectorBatchHasNoServerRequirement(t *testing.T) {
	f := newFixture(t)
	f.output = filepath.Join(f.scratch, "base-output")
	status, output := f.run("selector", `cd "$CI_RETIRE_FIXTURE_WORKSPACE"
"$CI_RETIRE" batch -- "$LEGION_INVENTORY_BAZEL" --batch "--output_base=$CI_RETIRE_FIXTURE_OUTPUT" query //...
mkdir -p "$CI_RETIRE_FIXTURE_OUTPUT/readonly/nested"
printf retained > "$CI_RETIRE_FIXTURE_OUTPUT/readonly/nested/file"
ln -s "$HOME/../protected" "$CI_RETIRE_FIXTURE_OUTPUT/protected-link"
chmod 0555 "$CI_RETIRE_FIXTURE_OUTPUT/readonly/nested" "$CI_RETIRE_FIXTURE_OUTPUT/readonly"`, "CI_RETIRE_FIXTURE_OUTPUT="+f.output)
	if status != 0 {
		t.Fatalf("status %d: %s", status, output)
	}
	f.retired()
	if _, err := os.Stat(filepath.Join(f.root, "server.pid")); !os.IsNotExist(err) {
		t.Fatal("batch invented a server", err)
	}
}

func TestSelectorFailureDoesNotBecomeUnused(t *testing.T) {
	f := newFixture(t)
	f.output = filepath.Join(f.scratch, "base-output")
	f.refused(f.run("selector", `cd "$CI_RETIRE_FIXTURE_WORKSPACE"
"$CI_RETIRE" batch -- "$LEGION_INVENTORY_BAZEL" --batch "--output_base=$CI_RETIRE_FIXTURE_OUTPUT" query //... || :`, "CI_RETIRE_FIXTURE_OUTPUT="+f.output, "CI_RETIRE_FIXTURE_QUERY_STATUS=17"))
}

func TestSelectorMissingWorktreePreservesPrimaryFailure(t *testing.T) {
	f := newFixture(t)
	f.output = filepath.Join(f.scratch, "base-output")
	body := "git worktree remove --force " + shellQuote(f.workspace) + "\nexit 17"
	cmd := f.command("selector", body)
	cmd.Dir = f.repository
	out, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState.ExitCode() != 17 {
		t.Fatalf("missing-worktree status = %v: %s", err, out)
	}
	if _, err := os.Stat(f.scratch); err != nil {
		t.Fatal("missing worktree discarded failed selector scratch", err)
	}
}

func TestSelectorConservativeBranchOwnsNoWorktree(t *testing.T) {
	f := newFixture(t)
	f.git("worktree", "remove", "--force", f.workspace)
	f.output = filepath.Join(f.scratch, "base-output")
	cmd := f.command("selector", ":")
	cmd.Dir = f.repository
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("unused selector: %v: %s", err, out)
	}
	f.retired()
	if len(f.calls()) != 0 {
		t.Fatal("unused selector invoked Bazel", f.calls())
	}
}

func TestCancellationAndExitedLeaderSettleDistinctGroups(t *testing.T) {
	for _, mode := range []string{"INT", "TERM", "timeout", "exited-leader"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			body := rawQuery + "\nCI_RETIRE_FIXTURE_ROLE=leader " + shellQuote(exe)
			if mode == "timeout" {
				body = rawQuery + "\nCI_RETIRE_FIXTURE_ROLE=leader timeout --signal=TERM 0.3s " + shellQuote(exe)
			}
			if mode == "exited-leader" {
				body = rawQuery + "\nCI_RETIRE_FIXTURE_ROLE=leader CI_RETIRE_FIXTURE_EXIT_LEADER=1 " + shellQuote(exe)
			}
			cmd := f.command("inventory", body)
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					cmd.Process.Kill()
				}
			})
			reader := waitPID(t, filepath.Join(f.root, "reader.pid"))
			leader := waitPID(t, filepath.Join(f.root, "leader.pid"))
			rg, rs, _ := fixtureStat(reader)
			lg, ls, _ := fixtureStat(leader)
			if mode != "exited-leader" && (rg == lg || rs != ls) {
				t.Fatalf("not a distinct-pgrp same-SID descendant: %d/%d %d/%d", rg, rs, lg, ls)
			}
			want := 0
			if mode == "INT" {
				want = 130
				cmd.Process.Signal(syscall.SIGINT)
			}
			if mode == "TERM" {
				want = 143
				cmd.Process.Signal(syscall.SIGTERM)
			}
			if mode == "timeout" {
				want = 124
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			settleDeadline := time.NewTimer(8 * time.Second)
			defer settleDeadline.Stop()
			select {
			case err := <-done:
				status := 0
				if err != nil {
					status = cmd.ProcessState.ExitCode()
				}
				if status != want {
					t.Fatalf("status %d want %d: %s", status, want, output.String())
				}
			case <-settleDeadline.C:
				t.Fatal("owned session did not settle")
			}
			if _, _, state := fixtureStat(reader); state != "" && state != "Z" {
				t.Fatalf("reader remains alive: %d %s", reader, state)
			}
			f.retired()
		})
	}
}

func TestCancellationDuringOriginalCaptureStopsMetadataClient(t *testing.T) {
	f := newFixture(t)
	cmd := f.command("inventory", rawQuery, "CI_RETIRE_FIXTURE_MODE=stalled-info")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
		}
	})
	metadata := waitPID(t, filepath.Join(f.root, "info.pid"))
	cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	settleDeadline := time.NewTimer(8 * time.Second)
	defer settleDeadline.Stop()
	select {
	case <-done:
		if status := cmd.ProcessState.ExitCode(); status != 143 {
			t.Fatalf("status %d want 143: %s", status, output.String())
		}
	case <-settleDeadline.C:
		t.Fatal("capture cancellation did not settle")
	}
	if _, _, state := fixtureStat(metadata); state != "" && state != "Z" {
		t.Fatalf("metadata client remains alive: %d %s", metadata, state)
	}
	f.refused(143, output.String())
}

func TestInvalidCLI(t *testing.T) {
	f := newFixture(t)
	cmd := exec.Command(f.binary, "run", "--kind", "unknown")
	cmd.Dir, cmd.Env = f.repository, f.env
	out, err := cmd.CombinedOutput()
	if err == nil || len(out) == 0 {
		t.Fatalf("wrong input accepted without diagnostic: %v %s", err, out)
	}
}

func waitPID(t *testing.T, path string) int {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
				return pid
			}
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("fixture did not publish its PID: %s", path)
		}
	}
}

func fixtureStat(pid int) (int, int, string) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, 0, ""
	}
	index := bytes.LastIndexByte(data, ')')
	fields := strings.Fields(string(data[index+1:]))
	if len(fields) < 20 {
		return 0, 0, ""
	}
	group, _ := strconv.Atoi(fields[2])
	sid, _ := strconv.Atoi(fields[3])
	return group, sid, fields[0]
}

func fixtureProcess(role string) int {
	root := os.Getenv("CI_RETIRE_FIXTURE_ROOT")
	if err := os.WriteFile(filepath.Join(root, role+".pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 98
	}
	if role == "initial-git" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
		<-signals
		return 143
	}
	if role == "server" || role == "reader" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
		if role == "reader" {
			for {
				<-signals
			}
		}
		if _, err := fmt.Fprint(os.Stdout, "r"); err != nil {
			return 93
		}
		<-signals
		return 0
	}
	if role == "leader" {
		exe, _ := os.Executable()
		cmd := exec.Command(exe)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CI_RETIRE_FIXTURE_ROLE=reader")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			return 97
		}
		if os.Getenv("CI_RETIRE_FIXTURE_EXIT_LEADER") != "" {
			deadline := time.NewTimer(time.Second)
			defer deadline.Stop()
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for {
				if _, err := os.Stat(filepath.Join(root, "reader.pid")); err == nil {
					return 0
				}
				select {
				case <-ticker.C:
				case <-deadline.C:
					return 91
				}
			}
		}
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
		<-signals
		return 0
	}
	cwd, _ := os.Getwd()
	args := os.Args[1:]
	file, err := os.OpenFile(filepath.Join(root, "calls.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return 96
	}
	json.NewEncoder(file).Encode(recordedCall{Directory: cwd, Args: args})
	file.Close()
	output := os.Getenv("CI_RETIRE_FIXTURE_OUTPUT")
	batch := false
	index := 0
	for index < len(args) && strings.HasPrefix(args[index], "-") {
		if args[index] == "--batch" {
			batch = true
		}
		index++
	}
	if index == len(args) {
		return 95
	}
	mode := os.Getenv("CI_RETIRE_FIXTURE_MODE")
	switch args[index] {
	case "info":
		if mode == "stalled-info" {
			if err := os.WriteFile(filepath.Join(root, "info.pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
				return 90
			}
			signals := make(chan os.Signal, 1)
			signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
			for {
				<-signals
			}
		}
		if mode == "bad-info" {
			return 23
		}
		values := map[string]string{"workspace": cwd, "output_base": output, "execution_root": filepath.Join(output, "execroot", "_main"), "bazel-bin": filepath.Join(root, "protected", "bin")}
		for _, name := range args[index+1:] {
			if value, ok := values[name]; ok {
				if len(args[index+1:]) == 1 {
					fmt.Println(value)
				} else {
					fmt.Println(name + ": " + value)
				}
			}
		}
	case "clean":
		if fifo := os.Getenv("CI_RETIRE_FIXTURE_CLEAN_FIFO"); fifo != "" {
			held, err := os.OpenFile(fifo, os.O_RDWR|syscall.O_NONBLOCK, 0)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 86
			}
			defer held.Close()
			if err := held.SetReadDeadline(time.Now().Add(8 * time.Second)); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 86
			}
			var released [1]byte
			if _, err := io.ReadFull(held, released[:]); err != nil || released[0] != 'r' {
				fmt.Fprintf(os.Stderr, "fixture cleanup release = %q, want %q (%v)\n", released[:], "r", err)
				return 86
			}
		}
		if procDir := os.Getenv("CI_RETIRE_FIXTURE_CLEAN_SETTLE"); procDir != "" {
			cli, err := os.ReadFile(filepath.Join(procDir, "cli.pid"))
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 86
			}
			children := filepath.Join(procDir, strings.TrimSpace(string(cli)), "task", "1", "children")
			if os.Getenv("CI_RETIRE_FIXTURE_CLEAN_TIMEOUT") != "" {
				signals := make(chan os.Signal, 1)
				signal.Notify(signals, syscall.SIGTERM)
				pid := strconv.Itoa(os.Getpid())
				task := filepath.Join(procDir, pid, "task", "1")
				if err := os.MkdirAll(task, 0700); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 86
				}
				stat, err := os.ReadFile("/proc/self/stat")
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 86
				}
				if err := os.WriteFile(filepath.Join(procDir, pid, "stat"), stat, 0600); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 86
				}
				if err := os.WriteFile(filepath.Join(task, "children"), nil, 0600); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 86
				}
				if err := os.WriteFile(children, []byte(pid), 0600); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 86
				}
				bound := time.NewTimer(expungeCommandWait + sessionWait)
				select {
				case <-signals:
					bound.Stop()
				case <-bound.C:
					fmt.Fprintln(os.Stderr, "fixture cleanup did not receive its timeout signal")
					return 86
				}
			}
			if err := os.WriteFile(children, []byte("999999\n"), 0600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 86
			}
		}
		if data, err := os.ReadFile(filepath.Join(root, "reader.pid")); err == nil {
			pid, _ := strconv.Atoi(string(data))
			if _, _, state := fixtureStat(pid); state != "" && state != "Z" {
				return 31
			}
		}
		if status := os.Getenv("CI_RETIRE_FIXTURE_CLEAN_STATUS"); status != "" {
			value, _ := strconv.Atoi(status)
			return value
		}
		if data, err := os.ReadFile(filepath.Join(output, "server", "server.pid.txt")); err == nil {
			pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
			syscall.Kill(pid, syscall.SIGTERM)
			deadline := time.NewTimer(2 * time.Second)
			ticker := time.NewTicker(time.Millisecond)
			defer deadline.Stop()
			defer ticker.Stop()
			for {
				err := syscall.Kill(pid, 0)
				if err == syscall.ESRCH {
					break
				}
				if err != nil {
					return 90
				}
				select {
				case <-ticker.C:
				case <-deadline.C:
					return 124
				}
			}
		}
		if err := os.RemoveAll(output); err != nil {
			return 94
		}
	case "query", "build":
		if status := os.Getenv("CI_RETIRE_FIXTURE_QUERY_STATUS"); status != "" && mode != "fail-after-server" {
			if mode == "state-write-failure" {
				limit := syscall.Rlimit{Cur: 0, Max: ^uint64(0)}
				if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRLIMIT64, uintptr(os.Getppid()), syscall.RLIMIT_FSIZE, uintptr(unsafe.Pointer(&limit)), 0, 0, 0); errno != 0 {
					return 77
				}
			}
			value, _ := strconv.Atoi(status)
			return value
		}
		os.MkdirAll(filepath.Join(output, "execroot"), 0700)
		os.WriteFile(filepath.Join(output, "DO_NOT_BUILD_HERE"), []byte(cwd), 0600)
		os.WriteFile(filepath.Join(output, "execroot", "DO_NOT_BUILD_HERE"), []byte(cwd), 0600)
		if strings.HasPrefix(mode, "materialized") {
			execution := filepath.Join(output, "execroot", "_main")
			os.MkdirAll(execution, 0700)
			if mode != "materialized-missing" {
				target := filepath.Join(cwd, "MODULE.bazel")
				if mode == "materialized-escape" {
					target = filepath.Join(root, "protected", "reader")
				}
				os.Symlink(target, filepath.Join(execution, "MODULE.bazel"))
			}
		}
		if !batch {
			serverDir := filepath.Join(output, "server")
			os.MkdirAll(serverDir, 0700)
			pidfile := filepath.Join(serverDir, "server.pid.txt")
			if _, err := os.Stat(pidfile); os.IsNotExist(err) {
				exe, _ := os.Executable()
				workspace := cwd
				if mode == "wrong-server" {
					workspace = root
				}
				cmd := exec.Command(exe, "--workspace_directory="+workspace, "--output_base="+output)
				cmd.Dir = root
				cmd.Env = append(os.Environ(), "CI_RETIRE_FIXTURE_ROLE=server")
				cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
				ready, publication, err := os.Pipe()
				if err != nil {
					return 93
				}
				defer ready.Close()
				cmd.Stdout = publication
				startErr := cmd.Start()
				publication.Close()
				if startErr != nil {
					return 93
				}
				published := false
				defer func() {
					if !published {
						cmd.Process.Kill()
						cmd.Wait()
					}
				}()
				if err := ready.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
					return 93
				}
				var acknowledged [1]byte
				if _, err := io.ReadFull(ready, acknowledged[:]); err != nil || acknowledged[0] != 'r' {
					fmt.Fprintf(os.Stderr, "fixture server readiness = %q, want %q (%v)\n", acknowledged[:], "r", err)
					return 93
				}
				if err := os.WriteFile(pidfile, []byte(strconv.Itoa(cmd.Process.Pid)), 0600); err != nil {
					return 93
				}
				published = true
				if mode == "dead-server" {
					cmd.Process.Kill()
					cmd.Wait()
				}
			}
			if mode == "metadata-symlink" {
				moved := filepath.Join(root, "server-moved")
				os.Rename(serverDir, moved)
				os.Symlink(moved, serverDir)
			}
		}
		if mode == "missing-marker" {
			os.Remove(filepath.Join(output, "DO_NOT_BUILD_HERE"))
		}
		if mode == "wrong-marker" {
			os.WriteFile(filepath.Join(output, "DO_NOT_BUILD_HERE"), []byte(root), 0600)
		}
		if mode == "fail-after-server" {
			value, _ := strconv.Atoi(os.Getenv("CI_RETIRE_FIXTURE_QUERY_STATUS"))
			return value
		}
		fmt.Println("//:leaf")
	default:
		return 92
	}
	return 0
}
