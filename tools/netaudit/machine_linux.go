package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type commandResult struct {
	Output []byte
	Stderr []byte
	Status int
}

type machine struct {
	root string
	run func(context.Context, []string) (commandResult, error)
	move func(int, string) error
	kill func(string) error
	watch func(int) (<-chan error, func(), error)
}

func nativeMachine() *machine {
	m := &machine{run: runCommand, watch: watchPID}
	m.move = func(pid int, group string) error { return os.WriteFile("/sys/fs/cgroup"+group+"/cgroup.procs", []byte(strconv.Itoa(pid)), 0o644) }
	m.kill = func(group string) error {
		return os.WriteFile("/sys/fs/cgroup"+group+"/cgroup.kill", []byte("1"), 0o644)
	}
	return m
}

func (m *machine) path(path string) string {
	if m.root == "" { return path }
	return filepath.Join(m.root, path)
}

func (m *machine) read(path string) ([]byte, error) { return os.ReadFile(m.path(path)) }
func (m *machine) write(path string, data []byte, mode fs.FileMode) error { return os.WriteFile(m.path(path), data, mode) }
func (m *machine) mkdir(path string, mode fs.FileMode) error { return os.MkdirAll(m.path(path), mode) }
func (m *machine) remove(path string) error { return os.Remove(m.path(path)) }
func (m *machine) exists(path string) bool { _, err := os.Stat(m.path(path)); return err == nil }
func (m *machine) inode(path string) (uint64, error) {
	info, err := os.Stat(m.path(path))
	if err != nil { return 0, err }
	return info.Sys().(*syscall.Stat_t).Ino, nil
}

func (m *machine) command(ctx context.Context, privileged bool, program string, args ...string) ([]byte, error) {
	argv := append([]string{program}, args...)
	if privileged { argv = append([]string{"sudo", "-n"}, argv...) }
	result, err := m.run(ctx, argv)
	if err != nil { return nil, err }
	if result.Status != 0 { return nil, fmt.Errorf("%s: exit %d", strings.Join(argv, " "), result.Status) }
	return result.Output, nil
}

func runCommand(ctx context.Context, args []string) (commandResult, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) { return os.ErrProcessDone }
		return err
	}
	cmd.WaitDelay = time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	result := commandResult{Output: out, Stderr: []byte(stderr.String())}
	if ctx.Err() != nil { return result, ctx.Err() }
	if err == nil { return result, nil }
	var exit *exec.ExitError
	if !errors.As(err, &exit) { return result, err }
	result.Status = exit.ExitCode()
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() { result.Status = 128 + int(status.Signal()) }
	return result, nil
}

func watchPID(pid int) (<-chan error, func(), error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil { return nil, nil, fmt.Errorf("pidfd_open(%d): %w", pid, err) }
	wake, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil { unix.Close(fd); return nil, nil, err }
	var once sync.Once
	done := make(chan error, 1)
	cancelled := make(chan struct{})
	cancel := func() { once.Do(func() { close(cancelled); var one [8]byte; binary.NativeEndian.PutUint64(one[:], 1); _, _ = unix.Write(wake, one[:]) }) }
	go func() {
		defer unix.Close(fd)
		defer unix.Close(wake)
		defer close(done)
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}, {Fd: int32(wake), Events: unix.POLLIN}}
		for {
			_, err := unix.Poll(fds, -1)
			if errors.Is(err, unix.EINTR) { continue }
			select { case <-cancelled: return; default: }
			if err != nil { done <- fmt.Errorf("pidfd readiness: %w", err); return }
			if fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0 { done <- nil; return }
		}
	}()
	return done, cancel, nil
}

func processUID(m *machine, pid int) (int, error) {
	data, err := m.read(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil { return 0, err }
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 && fields[0] == "Uid:" { return strconv.Atoi(fields[1]) }
	}
	return 0, errors.New("process UID not found")
}

func processParent(m *machine, pid int) (int, error) {
	data, err := m.read(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil { return 0, err }
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 { return 0, errors.New("invalid process stat") }
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 2 { return 0, errors.New("invalid process stat") }
	return strconv.Atoi(fields[1])
}

func (m *machine) membership(pid int) (string, error) {
	data, err := m.read(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil { return "", err }
	return procGroup(data)
}

func (m *machine) ambientGroups(excluded ...string) ([]string, error) {
	var result []string
	err := filepath.WalkDir(m.path("/sys/fs/cgroup"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil { return err }
		if !entry.IsDir() { return nil }
		group := strings.TrimPrefix(path, m.path("/sys/fs/cgroup"))
		if group == "" { return nil }
		if strings.Contains(group, "docker-") || strings.Contains(group, "libpod-") || strings.Contains(group, "kubepods") { return filepath.SkipDir }
		for _, prefix := range excluded { if group == prefix || strings.HasPrefix(group, prefix+"/") { return filepath.SkipDir } }
		data, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
		if err != nil { return err }
		if len(strings.TrimSpace(string(data))) > 0 { result = append(result, group) }
		return nil
	})
	return result, err
}

func waitEmpty(ctx context.Context, path string) error {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC|unix.IN_NONBLOCK)
	if err != nil { return err }
	defer unix.Close(fd)
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_MODIFY); err != nil { return err }
	for {
		data, err := os.ReadFile(path)
		if err != nil { return err }
		if strings.Contains(string(data), "populated 0") { return nil }
		if ctx.Err() != nil { return ctx.Err() }
		deadline, ok := ctx.Deadline()
		if !ok { return errors.New("cgroup empty wait needs a deadline") }
		ms := int(time.Until(deadline).Milliseconds())
		if ms < 0 { return context.DeadlineExceeded }
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, ms); err != nil && !errors.Is(err, unix.EINTR) { return err }
		var buffer [4096]byte
		_, _ = unix.Read(fd, buffer[:])
	}
}
