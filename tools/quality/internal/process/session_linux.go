//go:build linux

package process

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const prSetChildSubreaper = 36

var becomeSubreaper = sync.OnceValue(func() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_CHILD_SUBREAPER): %w", errno)
	}
	return nil
})

func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := becomeSubreaper(); err != nil && cmd.Err == nil {
		cmd.Err = err
	}
}

type member struct {
	pid   int
	start string
}

type task struct {
	member
	state           string
	parent, session int
}

func (t task) exited() bool { return t.state == "Z" || t.state == "X" || t.state == "x" }

var errWalkBound = errors.New("session walk exceeded its cleanup bound")

func liveSession(proc string, sid int, deadline time.Time) (live, orphans []member, err error) {
	self := os.Getpid()
	queue := []int{self}
	seen := map[int]bool{self: true}
	var readErr error
	for len(queue) > 0 {
		if !time.Now().Before(deadline) {
			return live, orphans, errors.Join(readErr, errWalkBound)
		}
		pid := queue[0]
		queue = queue[1:]
		children, err := childrenOf(proc, pid)
		if err != nil {
			if pid == self {
				return nil, nil, err
			}
			if !gone(err) {
				readErr = errors.Join(readErr, err)
			}
			continue
		}
		for _, child := range children {
			if seen[child] {
				continue
			}
			seen[child] = true
			t, err := readTask(proc, child)
			if gone(err) {
				continue
			}
			queue = append(queue, child)
			if err != nil {
				readErr = errors.Join(readErr, err)
				continue
			}
			if t.session != sid {
				continue
			}
			if !t.exited() {
				live = append(live, t.member)
			} else if t.parent == self && child != sid {
				orphans = append(orphans, t.member)
			}
		}
	}
	return live, orphans, readErr
}

func childrenOf(proc string, pid int) ([]int, error) {
	dir := filepath.Join(proc, strconv.Itoa(pid), "task")
	threads, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var children []int
	for _, thread := range threads {
		file := filepath.Join(dir, thread.Name(), "children")
		data, err := os.ReadFile(file)
		if gone(err) {
			if _, statErr := os.Stat(filepath.Join(dir, thread.Name())); gone(statErr) {
				continue
			}
			return nil, fmt.Errorf("%s is missing while its thread runs, so this kernel lists no children: %v", file, err)
		}
		if err != nil {
			return nil, err
		}
		for _, field := range strings.Fields(string(data)) {
			child, err := strconv.Atoi(field)
			if err != nil || child <= 0 {
				return nil, fmt.Errorf("%s/%s/children holds %q, not a pid", dir, thread.Name(), field)
			}
			children = append(children, child)
		}
	}
	return children, nil
}

func gone(err error) bool { return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) }

func readTask(proc string, pid int) (task, error) {
	fields, _, err := StatAfterComm(proc, pid)
	if err != nil {
		return task{}, err
	}
	if len(fields) < 20 {
		return task{}, fmt.Errorf("%s/%d/stat holds %d fields after comm, want at least 20", proc, pid, len(fields))
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return task{}, fmt.Errorf("%s/%d/stat: parent %q: %w", proc, pid, fields[1], err)
	}
	session, err := strconv.Atoi(fields[3])
	if err != nil {
		return task{}, fmt.Errorf("%s/%d/stat: session %q: %w", proc, pid, fields[3], err)
	}
	return task{member: member{pid: pid, start: fields[19]}, state: fields[0], parent: parent, session: session}, nil
}

func killMember(proc string, sid int, m member) error {
	p, err := os.FindProcess(m.pid)
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	if err != nil {
		return err
	}
	defer p.Release()
	t, err := readTask(proc, m.pid)
	if gone(err) {
		return nil
	}
	if err != nil || t.session != sid || t.exited() || t.start != m.start {
		return err
	}
	err = p.Kill()
	if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func reap(orphans []member) (pending []member, err error) {
	for _, m := range orphans {
		var status syscall.WaitStatus
		wpid, waitErr := syscall.Wait4(m.pid, &status, syscall.WNOHANG, nil)
		switch {
		case waitErr != nil && !errors.Is(waitErr, syscall.ECHILD):
			err = errors.Join(err, fmt.Errorf("reap pid %d: %w", m.pid, waitErr))
		case waitErr == nil && wpid == 0:
			pending = append(pending, m)
		}
	}
	return pending, err
}

func stopSession(sid int) error {
	return stopSessionAt("/proc", sid)
}

func stopSessionAt(proc string, sid int) error {
	deadline := time.Now().Add(CleanupWait)
	var completeErr error
	empty := 0
	for {
		members, orphans, walkErr := liveSession(proc, sid, deadline)
		pending, reapErr := reap(orphans)
		if len(members) == 0 && len(pending) == 0 && walkErr == nil && reapErr == nil {
			if empty++; empty == 2 {
				return nil
			}
		} else {
			empty = 0
		}
		if !errors.Is(walkErr, errWalkBound) {
			completeErr = walkErr
		} else if completeErr != nil {
			walkErr = errors.Join(fmt.Errorf("last complete walk: %w", completeErr), walkErr)
		}
		var killErr error
		for _, m := range members {
			if !time.Now().Before(deadline) {
				break
			}
			if err := killMember(proc, sid, m); err != nil {
				killErr = errors.Join(killErr, fmt.Errorf("kill pid %d: %w", m.pid, err))
			}
		}
		for _, m := range pending {
			if err := syscall.Kill(m.pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				killErr = errors.Join(killErr, fmt.Errorf("kill orphan pid %d: %w", m.pid, err))
			}
		}
		if !time.Now().Before(deadline) {
			return incomplete(sid, members, pending, walkErr, killErr, reapErr)
		}
		time.Sleep(min(pollInterval, time.Until(deadline)))
	}
}

func incomplete(sid int, members, pending []member, errs ...error) error {
	if len(pending) > 0 {
		pids := make([]string, 0, len(pending))
		for _, m := range pending {
			pids = append(pids, strconv.Itoa(m.pid))
		}
		errs = append(errs, fmt.Errorf("orphans not yet collected: %s", strings.Join(pids, ", ")))
	}
	errs = append(errs, errors.New("session cleanup incomplete"))
	return fmt.Errorf("session %d not observed empty of live processes within %v (%d last seen): %w", sid, CleanupWait, len(members), errors.Join(errs...))
}
