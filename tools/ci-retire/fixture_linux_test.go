//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestFixtureCopyRefusal(t *testing.T) {
	for _, role := range []string{"", "cli", "settle-cli", "bazel", "leader", "reader", "server", "initial-git", "unknown"} {
		t.Run(role, func(t *testing.T) {
			t.Setenv("CI_RETIRE_FIXTURE_ROLE", role)
			err := fixtureCopyRefusal()
			cmd, commandErr := fixtureRoleCommand("reader")
			if role == "" && (commandErr != nil || cmd == nil) {
				t.Fatalf("ordinary test process cannot construct a fixture copy: %v", commandErr)
			}
			if role != "" && (commandErr == nil || cmd != nil) {
				t.Fatalf("process marked as %q constructed a fixture copy: %v", role, commandErr)
			}
			if role == "" && err != nil {
				t.Fatalf("ordinary test process cannot start a fixture: %v", err)
			}
			if role != "" && err == nil {
				t.Fatalf("process marked as %q can start another test binary copy", role)
			}
		})
	}
}

func TestFixtureCommandStopReapsChild(t *testing.T) {
	running := startFixtureEcho(t, false)
	cmd := running.cmd
	before, err := readProcess(cmd.Process.Pid)
	if err != nil || before.exited() || before.Parent != os.Getpid() {
		t.Fatalf("fixture is not a live child: %+v (%v)", before, err)
	}
	stopped := make(chan struct{})
	go func() {
		running.stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		<-running.done
		t.Fatal("fixture cleanup did not stop its child")
	}
	if _, err := readProcess(cmd.Process.Pid); !processGone(err) {
		t.Fatalf("stopped fixture was not reaped: %v", err)
	}
}

func TestFixturePIDCleanup(t *testing.T) {
	for _, owned := range []bool{false, true} {
		t.Run(strconv.FormatBool(owned), func(t *testing.T) {
			root := t.TempDir()
			marker := root
			if !owned {
				marker = root + "-other"
			}
			running := startFixtureEcho(t, false, "CI_RETIRE_FIXTURE_ROOT="+marker)
			cmd := running.cmd
			if err := os.WriteFile(filepath.Join(root, "bazel.pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0600); err != nil {
				t.Fatal(err)
			}
			stopFixtureProcesses(root)
			if owned {
				select {
				case <-running.done:
					if cmd.ProcessState.Success() {
						t.Fatal("owned cleanup fixture exited without being killed")
					}
				case <-time.After(2 * time.Second):
					t.Fatal("owned bazel.pid process survived cleanup")
				}
			} else {
				running.acknowledge(t)
			}
		})
	}
}

func fixtureCopyRefusal() error {
	if role := os.Getenv("CI_RETIRE_FIXTURE_ROLE"); role != "" {
		return fmt.Errorf("this process has CI_RETIRE_FIXTURE_ROLE=%q set but runs tests: TestMain did not select its fixture role, so another copy would run the tests again", role)
	}
	return nil
}

func fixtureRoleCommand(role string, args ...string) (*exec.Cmd, error) {
	if err := fixtureCopyRefusal(); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "CI_RETIRE_FIXTURE_ROLE="+role)
	return cmd, nil
}

type fixtureCommand struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func startFixtureCommand(t *testing.T, cmd *exec.Cmd) *fixtureCommand {
	t.Helper()
	if err := fixtureCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	running := &fixtureCommand{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(running.done)
	}()
	t.Cleanup(running.stop)
	return running
}

func (running *fixtureCommand) stop() {
	select {
	case <-running.done:
	default:
		_ = running.cmd.Process.Kill()
		<-running.done
	}
}

func (running *fixtureCommand) wait(t *testing.T, out *bytes.Buffer, want int) {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	select {
	case <-running.done:
		if got := running.cmd.ProcessState.ExitCode(); got != want {
			t.Fatalf("status %d want %d: %s", got, want, out.String())
		}
	case <-deadline.C:
		running.stop()
		t.Fatalf("fixture did not settle: %s", out.String())
	}
}

func stopFixtureProcesses(root string) {
	for _, name := range []string{"server.pid", "reader.pid", "leader.pid", "info.pid", "initial-git.pid", "bazel.pid"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(string(bytes.TrimSpace(data)))
		if err != nil || pid <= 1 {
			continue
		}
		before, err := readProcess(pid)
		if err != nil {
			continue
		}
		environment, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
		if err == nil && bytes.Contains(environment, []byte("CI_RETIRE_FIXTURE_ROOT="+root+"\x00")) {
			_ = signalMember(before, syscall.SIGKILL)
		}
	}
}

func readFixtureReady(reader *os.File, limit time.Duration) error {
	if err := reader.SetReadDeadline(time.Now().Add(limit)); err != nil {
		return err
	}
	var acknowledged [1]byte
	if _, err := io.ReadFull(reader, acknowledged[:]); err != nil {
		return err
	}
	if acknowledged[0] != 'r' {
		return fmt.Errorf("fixture readiness = %q, want %q", acknowledged[:], "r")
	}
	return nil
}

func startFixtureServer(root, pidfile, workspace, output string, dead bool) error {
	cmd, err := fixtureRoleCommand("server", "--workspace_directory="+workspace, "--output_base="+output)
	if err != nil {
		return err
	}
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	ready, publication, err := os.Pipe()
	if err != nil {
		return err
	}
	defer ready.Close()
	cmd.Stdout = publication
	startErr := cmd.Start()
	publication.Close()
	if startErr != nil {
		return startErr
	}
	published := false
	defer func() {
		if !published || dead {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	if err := readFixtureReady(ready, 3*time.Second); err != nil {
		return err
	}
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(cmd.Process.Pid)), 0600); err != nil {
		return err
	}
	published = true
	return nil
}

type fixtureEcho struct {
	*fixtureCommand
	input  io.WriteCloser
	output *os.File
}

func (echo *fixtureEcho) acknowledge(t *testing.T) {
	t.Helper()
	if _, err := echo.input.Write([]byte{'r'}); err != nil {
		t.Fatalf("echo fixture did not accept a fresh request: %v", err)
	}
	if err := readFixtureReady(echo.output, 3*time.Second); err != nil {
		t.Fatalf("echo fixture did not answer a fresh request: %v", err)
	}
}

func startFixtureEcho(t *testing.T, empty bool, env ...string) *fixtureEcho {
	t.Helper()
	cmd := exec.Command("/bin/cat")
	cmd.Env = append(os.Environ(), env...)
	if empty {
		cmd.Args = []string{""}
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		reader.Close()
		writer.Close()
	})
	cmd.Stdout = writer
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdin.Close() })
	running := startFixtureCommand(t, cmd)
	writer.Close()
	echo := &fixtureEcho{fixtureCommand: running, input: stdin, output: reader}
	echo.acknowledge(t)
	return echo
}

func makeFixtureFIFO(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
}

type fixturePhase struct {
	f       *fixture
	procDir string
}

func newFixturePhase(f *fixture) *fixturePhase {
	f.t.Helper()
	phase := &fixturePhase{f: f, procDir: filepath.Join(f.root, "proc")}
	if err := os.Mkdir(phase.procDir, 0700); err != nil {
		f.t.Fatal(err)
	}
	return phase
}

func (phase *fixturePhase) command(body string, env ...string) *exec.Cmd {
	phase.f.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		phase.f.t.Fatal(err)
	}
	env = append(env, "CI_RETIRE_FIXTURE_ROLE=settle-cli", "CI_RETIRE_SETTLE_PROC="+phase.procDir)
	cmd := phase.f.command("inventory", body, env...)
	cmd.Path, cmd.Args[0] = exe, exe
	return cmd
}

func (phase *fixturePhase) settlementFIFO() string {
	phase.f.t.Helper()
	fifo := filepath.Join(phase.procDir, "999999", "stat")
	makeFixtureFIFO(phase.f.t, fifo)
	return fifo
}

func (phase *fixturePhase) signal(running *fixtureCommand, incoming syscall.Signal) {
	phase.f.t.Helper()
	if err := running.cmd.Process.Signal(incoming); err != nil {
		phase.f.t.Fatal(err)
	}
	waitSignalDelivered(phase.f.t, filepath.Join(phase.procDir, "signal-delivered"))
}

func (phase *fixturePhase) releaseSettlement(writer *os.File) {
	phase.f.t.Helper()
	cli := waitPID(phase.f.t, filepath.Join(phase.procDir, "cli.pid"))
	if err := os.WriteFile(filepath.Join(phase.procDir, strconv.Itoa(cli), "task", "1", "children"), nil, 0600); err != nil {
		phase.f.t.Fatal(err)
	}
	if _, err := writer.WriteString("999999 (done) Z 1 1 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1\n"); err != nil {
		phase.f.t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		phase.f.t.Fatal(err)
	}
}

func fixtureClean(root, output string) int {
	if err := holdFixtureCleanup(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 86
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
		pid, _ := strconv.Atoi(string(bytes.TrimSpace(data)))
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
	return 0
}

func holdFixtureCleanup() error {
	if fifo := os.Getenv("CI_RETIRE_FIXTURE_CLEAN_FIFO"); fifo != "" {
		held, err := os.OpenFile(fifo, os.O_RDWR|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer held.Close()
		if err := readFixtureReady(held, 8*time.Second); err != nil {
			return err
		}
	}
	procDir := os.Getenv("CI_RETIRE_FIXTURE_CLEAN_SETTLE")
	if procDir == "" {
		return nil
	}
	cli, err := os.ReadFile(filepath.Join(procDir, "cli.pid"))
	if err != nil {
		return err
	}
	children := filepath.Join(procDir, string(bytes.TrimSpace(cli)), "task", "1", "children")
	if os.Getenv("CI_RETIRE_FIXTURE_CLEAN_TIMEOUT") != "" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		defer signal.Stop(signals)
		pid := strconv.Itoa(os.Getpid())
		task := filepath.Join(procDir, pid, "task", "1")
		if err := os.MkdirAll(task, 0700); err != nil {
			return err
		}
		stat, err := os.ReadFile("/proc/self/stat")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(procDir, pid, "stat"), stat, 0600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(task, "children"), nil, 0600); err != nil {
			return err
		}
		if err := os.WriteFile(children, []byte(pid), 0600); err != nil {
			return err
		}
		bound := time.NewTimer(expungeCommandWait + sessionWait)
		defer bound.Stop()
		select {
		case <-signals:
		case <-bound.C:
			return errors.New("fixture cleanup did not receive its timeout signal")
		}
	}
	return os.WriteFile(children, []byte("999999\n"), 0600)
}
