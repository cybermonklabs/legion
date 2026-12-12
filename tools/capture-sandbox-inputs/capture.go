package main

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
)

type recorder struct {
	root         string
	out          string
	architecture string
	stdout       io.Writer
	stderr       io.Writer
}

type observation struct {
	label string
	args  []string
}

var hostObservations = []observation{
	{"docker-version", []string{"docker", "version", "--format", "{{json .}}"}},
	{"docker-info", []string{"docker", "info", "--format", "{{json .}}"}},
	{"buildx-version", []string{"docker", "buildx", "version"}},
	{"buildx-inspect", []string{"docker", "buildx", "inspect", "--bootstrap"}},
	{"compose-version", []string{"docker", "compose", "version"}},
	{"skopeo-version", []string{"skopeo", "--version"}},
	{"iptables-save", []string{"sudo", "-n", "iptables-save"}},
	{"ip6tables-save", []string{"sudo", "-n", "ip6tables-save"}},
	{"self-cgroup", []string{"cat", "/proc/self/cgroup"}},
	{"docker-control-group", []string{"systemctl", "show", "docker", "-p", "ControlGroup"}},
	{"resolv-conf", []string{"cat", "/etc/resolv.conf"}},
	{"resolvectl-status", []string{"resolvectl", "status"}},
	{"locale-a", []string{"locale", "-a"}},
}

func (r *recorder) observe(ctx context.Context, observations []observation) error {
	statuses, err := os.OpenFile(filepath.Join(r.out, "host", "statuses"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	var problems []error
	for _, o := range observations {
		if ctx.Err() != nil {
			break
		}
		status, err := r.capture(ctx, "host", o.label, o.args...)
		problems = append(problems, err)
		_, err = fmt.Fprintf(statuses, "%s %d\n", o.label, status)
		problems = append(problems, err)
	}
	return errors.Join(append(problems, statuses.Close())...)
}

// capture uses apt_capture's file formats: single-quoted argv, raw streams, a
// command-prefixed stdout fixture, and the real shell-style exit status.
func (r *recorder) capture(ctx context.Context, directory, label string, args ...string) (status int, err error) {
	prefix := filepath.Join(r.out, directory, label)
	var line strings.Builder
	line.WriteString("# command:")
	for _, arg := range args {
		line.WriteString(" '")
		line.WriteString(strings.ReplaceAll(arg, "'", "'\\''"))
		line.WriteString("'")
	}
	line.WriteByte('\n')
	if err := os.WriteFile(prefix+".command", []byte(line.String()), 0o644); err != nil {
		return 1, err
	}
	stdout, err := os.Create(prefix + ".stdout")
	if err != nil {
		return 1, err
	}
	defer func() { err = errors.Join(err, stdout.Close()) }()
	stderr, err := os.Create(prefix + ".stderr")
	if err != nil {
		return 1, err
	}
	defer func() { err = errors.Join(err, stderr.Close()) }()
	status, runErr := runProcess(ctx, r.root, stdout, stderr, args...)
	if runErr != nil {
		// A process that could not start has no stderr of its own. Retain the
		// launch error, just as the shell did for an absent optional program.
		if _, err := fmt.Fprintln(stderr, runErr); err != nil {
			return status, errors.Join(runErr, err)
		}
	}
	fixture, err := os.Create(prefix + ".txt")
	if err != nil {
		return status, err
	}
	_, commandErr := io.WriteString(fixture, line.String())
	_, seekErr := stdout.Seek(0, io.SeekStart)
	_, copyErr := io.Copy(fixture, stdout)
	fixtureErr := errors.Join(commandErr, seekErr, copyErr, fixture.Close())
	statusErr := os.WriteFile(prefix+".status", []byte(fmt.Sprintf("%d\n", status)), 0o644)
	_, outSeekErr := stdout.Seek(0, io.SeekStart)
	_, outErr := io.Copy(r.stdout, stdout)
	_, errSeekErr := stderr.Seek(0, io.SeekStart)
	_, errErr := io.Copy(r.stderr, stderr)
	// Nonzero child exits (including launch failures) are in status, not an I/O
	// failure: host observations must continue past optional absent programs.
	return status, errors.Join(fixtureErr, statusErr, outSeekErr, outErr, errSeekErr, errErr)
}

// Files, not pipes: inherited descriptors cannot hold Wait open. Each command
// gets a process group so cancellation also kills shell/parser descendants.
func runProcess(ctx context.Context, dir string, stdout, stderr *os.File, args ...string) (int, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	err := cmd.Run()
	if cmd.ProcessState != nil {
		if state, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && state.Signaled() {
			return 128 + int(state.Signal()), nil
		}
		var exit *exec.ExitError
		if err == nil || errors.As(err, &exit) {
			return cmd.ProcessState.ExitCode(), nil
		}
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return 127, err
	}
	return 126, err
}
