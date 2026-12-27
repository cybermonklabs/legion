//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

var sessionProcRoot = "/proc"

type processIdentity struct {
	PID   int
	Start string
	SID   int
}

type process struct {
	processIdentity
	Parent int
	Group  int
	State  string
}

func (p process) exited() bool { return p.State == "Z" || p.State == "X" || p.State == "x" }

type lifetimeCancellation struct {
	signals chan os.Signal
	stop    chan struct{}
	done    chan struct{}
	status  atomic.Int32
	result  *lifetimeResult
}

var activeCancellation *lifetimeCancellation

func beginCancellation(result *lifetimeResult) func() int {
	c := &lifetimeCancellation{signals: make(chan os.Signal, 8), stop: make(chan struct{}), done: make(chan struct{}), result: result}
	activeCancellation = c
	signal.Notify(c.signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go c.receiveSignals()
	return func() int {
		status := c.finish()
		activeCancellation = nil
		return status
	}
}

func (c *lifetimeCancellation) recordSignal(incoming os.Signal) {
	status := 128 + int(incoming.(syscall.Signal))
	c.result.record(status)
	c.status.CompareAndSwap(0, int32(status))
}

func (c *lifetimeCancellation) receiveSignals() {
	defer close(c.done)
	for {
		select {
		case <-c.stop:
			c.drainSignals()
			return
		default:
		}
		select {
		case incoming := <-c.signals:
			c.recordSignal(incoming)
		case <-c.stop:
			c.drainSignals()
			return
		}
	}
}

func (c *lifetimeCancellation) drainSignals() {
	for {
		select {
		case incoming := <-c.signals:
			c.recordSignal(incoming)
		default:
			return
		}
	}
}

func (c *lifetimeCancellation) finish() int {
	signal.Stop(c.signals)
	close(c.stop)
	<-c.done
	return c.result.load()
}

func cancellationStatus() int {
	if activeCancellation == nil {
		return 0
	}
	return int(activeCancellation.status.Load())
}

func openState(path string, create bool) (*os.File, error) {
	flags := syscall.O_RDWR | syscall.O_CLOEXEC | syscall.O_NOFOLLOW
	if create {
		flags |= syscall.O_CREAT | syscall.O_EXCL
	}
	fd, err := syscall.Open(path, flags, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	deadline := time.Now().Add(sessionWait)
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || !time.Now().Before(deadline) {
			file.Close()
			return nil, fmt.Errorf("state lock could not be acquired within bound: %w", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("state must be a regular file: %s: %v", path, err)
	}
	return file, nil
}

func recordIdentity(path string) (identity, error) {
	if err := noSymlinkAncestors(path); err != nil {
		return identity{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return identity{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return identity{}, fmt.Errorf("cannot identify %s", path)
	}
	return identity{Path: path, Device: uint64(stat.Dev), Inode: stat.Ino, Mode: uint32(info.Mode())}, nil
}

func exitStatus(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exit.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "ci-retire:", err)
	return 1
}

func becomeSubreaper() error {
	_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, 36, 1, 0)
	if errno != 0 {
		return fmt.Errorf("prctl child subreaper: %w", errno)
	}
	return nil
}

func readProcess(pid int) (process, error) {
	return readProcessAt("/proc", pid)
}

func readProcessAt(proc string, pid int) (process, error) {
	data, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "stat"))
	if err != nil {
		return process{}, err
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return process{}, fmt.Errorf("invalid stat for pid %d", pid)
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		return process{}, fmt.Errorf("short stat for pid %d", pid)
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return process{}, err
	}
	group, err := strconv.Atoi(fields[2])
	if err != nil {
		return process{}, err
	}
	sid, err := strconv.Atoi(fields[3])
	if err != nil {
		return process{}, err
	}
	return process{processIdentity: processIdentity{PID: pid, Start: fields[19], SID: sid}, Parent: parent, Group: group, State: fields[0]}, nil
}

func processGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func processChildren(proc string, pid int) ([]int, bool, error) {
	dir := filepath.Join(proc, strconv.Itoa(pid), "task")
	threads, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	var children []int
	incomplete := false
	var uncertainty error
	for _, thread := range threads {
		path := filepath.Join(dir, thread.Name(), "children")
		data, err := os.ReadFile(path)
		if processGone(err) {
			if _, statErr := os.Stat(filepath.Dir(path)); processGone(statErr) {
				continue
			}
			uncertainty = errors.Join(uncertainty, fmt.Errorf("cannot establish process descendants: %s", path))
			continue
		}
		if err != nil {
			uncertainty = errors.Join(uncertainty, err)
			continue
		}
		for _, value := range strings.Fields(string(data)) {
			child, err := strconv.Atoi(value)
			if err == nil && child == 0 {
				incomplete = true
				continue
			}
			if err != nil || child <= 1 {
				uncertainty = errors.Join(uncertainty, fmt.Errorf("invalid child pid %q", value))
				continue
			}
			children = append(children, child)
		}
	}
	return children, incomplete, uncertainty
}

func sessionMembers(sid int, deadline time.Time) ([]process, bool, error) {
	return sessionMembersAt(sessionProcRoot, sid, deadline)
}

func sessionMembersAt(proc string, sid int, deadline time.Time) ([]process, bool, error) {
	queue := []int{os.Getpid()}
	seen := make(map[int]bool)
	var members []process
	incomplete := false
	var uncertainty error
	for len(queue) > 0 {
		if len(seen) >= 4096 || !time.Now().Before(deadline) {
			return members, incomplete, errors.Join(uncertainty, errors.New("owned descendant walk exceeded its bound"))
		}
		pid := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		children, partial, err := processChildren(proc, pid)
		incomplete = incomplete || partial
		if processGone(err) && pid != os.Getpid() {
			continue
		}
		if err != nil {
			uncertainty = errors.Join(uncertainty, err)
		}
		for _, child := range children {
			p, err := readProcessAt(proc, child)
			if processGone(err) {
				continue
			}
			if err != nil {
				uncertainty = errors.Join(uncertainty, err)
				continue
			}
			queue = append(queue, child)
			if p.SID == sid {
				members = append(members, p)
			}
		}
	}
	return members, incomplete, uncertainty
}

func signalMember(expected process, sig syscall.Signal) error {
	current, err := readProcess(expected.PID)
	if processGone(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.processIdentity != expected.processIdentity {
		return fmt.Errorf("process identity changed for pid %d", expected.PID)
	}
	if current.exited() {
		return nil
	}
	if err := syscall.Kill(current.PID, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func signalSession(sid int, sig syscall.Signal, deadline time.Time) error {
	members, _, err := sessionMembers(sid, deadline)
	for _, member := range members {
		err = errors.Join(err, signalMember(member, sig))
	}
	return err
}

func settleSession(sid int, result *lifetimeResult) error {
	deadline := time.Now().Add(sessionWait)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	empty := 0
	var uncertainty error
	for {
		members, incomplete, walkErr := sessionMembers(sid, deadline)
		if walkErr != nil {
			result.record(1)
		}
		uncertainty = errors.Join(uncertainty, walkErr)
		pending := 0
		for _, member := range members {
			if member.exited() && member.Parent == os.Getpid() {
				current, err := readProcessAt(sessionProcRoot, member.PID)
				if processGone(err) {
					continue
				}
				if err != nil || current.processIdentity != member.processIdentity {
					result.record(1)
					uncertainty = errors.Join(uncertainty, fmt.Errorf("cannot establish orphan identity: %d: %v", member.PID, err))
					continue
				}
				var status syscall.WaitStatus
				pid, err := syscall.Wait4(member.PID, &status, syscall.WNOHANG, nil)
				if err != nil && !errors.Is(err, syscall.ECHILD) {
					result.record(1)
					uncertainty = errors.Join(uncertainty, err)
				}
				if pid == 0 && err == nil {
					pending++
				}
			} else if !member.exited() {
				pending++
				err := signalMember(member, syscall.SIGKILL)
				if err != nil {
					result.record(1)
				}
				uncertainty = errors.Join(uncertainty, err)
			}
		}
		if pending == 0 && walkErr == nil && !incomplete {
			empty++
		} else {
			empty = 0
		}
		if empty >= 2 {
			return uncertainty
		}
		if !time.Now().Before(deadline) {
			result.record(1)
			return errors.Join(uncertainty, fmt.Errorf("owned SID %d not observed empty before settlement bound", sid))
		}
		<-ticker.C
	}
}

func runOwned(cmd *exec.Cmd, limit time.Duration, stopOnCancel bool) (int, error) {
	var result *lifetimeResult
	if activeCancellation != nil && !stopOnCancel {
		result = activeCancellation.result
	}
	return runOwnedResult(cmd, limit, stopOnCancel, result)
}

func waitOwned(cmd *exec.Cmd, done chan<- struct{}, local, result *lifetimeResult) {
	local.record(exitStatus(cmd.Wait()))
	result.record(local.load())
	done <- struct{}{}
}

func runOwnedResult(cmd *exec.Cmd, limit time.Duration, stopOnCancel bool, result *lifetimeResult) (int, error) {
	if os.Getenv("LEGION_RETIRE_SESSION") == "1" {
		return runNested(cmd, limit)
	}
	if err := becomeSubreaper(); err != nil {
		result.record(1)
		return 1, err
	}
	if activeCancellation == nil {
		stop := beginCancellation(result)
		defer stop()
	}
	if stopOnCancel {
		if cancelled := cancellationStatus(); cancelled != 0 {
			return cancelled, nil
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		result.record(1)
		return 1, err
	}
	sid := cmd.Process.Pid
	var local lifetimeResult
	done := make(chan struct{}, 1)
	go waitOwned(cmd, done, &local, result)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	var timer *time.Timer
	var timeout <-chan time.Time
	if limit > 0 {
		timer = time.NewTimer(limit)
		timeout = timer.C
		defer timer.Stop()
	}
	var firstSignal time.Time
	var signalErr error
	for {
		select {
		case <-done:
			return local.load(), errors.Join(signalErr, settleSession(sid, result))
		case <-ticker.C:
			if stopOnCancel {
				if cancelled := cancellationStatus(); cancelled != 0 && firstSignal.IsZero() {
					firstSignal = time.Now()
					signalErr = errors.Join(signalErr, signalSession(sid, syscall.Signal(cancelled-128), time.Now().Add(sessionWait)))
				}
			}
			if !firstSignal.IsZero() && time.Since(firstSignal) >= 100*time.Millisecond {
				signalErr = errors.Join(signalErr, signalSession(sid, syscall.SIGKILL, time.Now().Add(sessionWait)))
				select {
				case <-done:
					return local.load(), errors.Join(signalErr, settleSession(sid, result))
				case <-time.After(sessionWait):
					result.record(1)
					return local.load(), errors.Join(signalErr, errors.New("owned command did not exit within settlement bound"))
				}
			}
		case <-timeout:
			timeout = nil
			local.record(124)
			result.record(local.load())
			if firstSignal.IsZero() {
				firstSignal = time.Now()
			}
			signalErr = errors.Join(signalErr, signalSession(sid, syscall.SIGTERM, time.Now().Add(sessionWait)))
		}
	}
}

func runNested(cmd *exec.Cmd, limit time.Duration) (int, error) {
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return 1, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if limit == 0 {
		return exitStatus(<-done), nil
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-done:
		return exitStatus(err), nil
	case <-timer.C:
		cmd.Process.Kill()
		select {
		case <-done:
			return 124, errors.New("nested metadata command exceeded its safety bound")
		case <-time.After(sessionWait):
			return 124, errors.New("nested metadata command did not settle")
		}
	}
}

func reapServerOnce(expected processIdentity) (bool, error) {
	current, err := readProcess(expected.PID)
	if processGone(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if current.processIdentity != expected {
		return true, nil
	}
	if !current.exited() || current.Parent != os.Getpid() {
		return false, nil
	}
	var status syscall.WaitStatus
	pid, err := syscall.Wait4(expected.PID, &status, syscall.WNOHANG, nil)
	if err != nil && !errors.Is(err, syscall.ECHILD) {
		return false, err
	}
	return pid == expected.PID || errors.Is(err, syscall.ECHILD), nil
}

func waitServerGone(expected processIdentity, deadline time.Time) error {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := readProcess(expected.PID)
		if processGone(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.processIdentity != expected {
			return nil
		}
		if current.exited() {
			if current.Parent == os.Getpid() {
				var status syscall.WaitStatus
				if _, err := syscall.Wait4(current.PID, &status, syscall.WNOHANG, nil); err != nil && !errors.Is(err, syscall.ECHILD) {
					return err
				}
			}
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("recorded server pid %d remains alive after expunge", expected.PID)
		}
		<-ticker.C
	}
}

func (s *lifetime) discoverAdoptedServer() error {
	s.Server, s.ServerArgs = processIdentity{}, ""
	children, incomplete, err := processChildren("/proc", os.Getpid())
	if err != nil || incomplete {
		return errors.Join(err, errors.New("nested server descendant snapshot is uncertain"))
	}
	var matched *lifetime
	seen := make(map[int]bool, len(children))
	for _, pid := range children {
		if seen[pid] {
			continue
		}
		seen[pid] = true
		proc, err := readProcess(pid)
		if processGone(err) {
			continue
		}
		if err != nil {
			return err
		}
		if proc.Parent != os.Getpid() {
			continue
		}
		status, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
		if processGone(err) {
			continue
		}
		if err != nil {
			return err
		}
		leader, identified := false, false
		for _, line := range strings.Split(string(status), "\n") {
			if strings.HasPrefix(line, "Tgid:") {
				tgid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Tgid:")))
				if err != nil {
					return err
				}
				leader = tgid == pid
				identified = true
				break
			}
		}
		if !identified {
			return errors.New("adopted task has no thread-group identity")
		}
		if !leader {
			continue
		}
		if proc.exited() {
			return errors.New("exited adopted child has no live nested-server argv proof")
		}
		argv, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
		if processGone(err) {
			continue
		}
		if err != nil {
			return err
		}
		if strings.Trim(string(argv), "\x00") == "" {
			if _, err := readProcess(pid); processGone(err) {
				continue
			} else if err != nil {
				return err
			}
			return errors.New("adopted child has no live nested-server argv proof")
		}
		output, workspace := "", ""
		for _, arg := range strings.Split(string(argv), "\x00") {
			if value, ok := strings.CutPrefix(arg, "--output_base="); ok {
				output = value
			}
			if value, ok := strings.CutPrefix(arg, "--workspace_directory="); ok {
				workspace = value
			}
		}
		if workspace != s.Workspace || output == "" {
			continue
		}
		if matched != nil {
			return fmt.Errorf("multiple live adopted servers name nested workspace: %d and %d", matched.Server.PID, pid)
		}
		candidate := *s
		candidate.Output = output
		candidate.Execution = filepath.Join(output, "execroot", "_main")
		if err := candidate.captureOutput(true); err != nil {
			return err
		}
		if candidate.Server != proc.processIdentity {
			return errors.New("nested server PID metadata differs from adopted live process")
		}
		matched = &candidate
	}
	if matched != nil {
		*s = *matched
	}
	return nil
}
