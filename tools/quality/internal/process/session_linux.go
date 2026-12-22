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

// prSetChildSubreaper is prctl's PR_SET_CHILD_SUBREAPER (linux/prctl.h).
const prSetChildSubreaper = 36

// becomeSubreaper makes this process the reaper of its descendants' orphans, once, before its first
// command starts. A session member whose parent exits then moves to this process, not to init or
// systemd --user, so every member of a session this process started stays in its own tree, and
// the cleanup walks that tree rather than every process on the machine. While this process runs,
// an orphan of any command it started sees it as its parent; one that exits on its own stays a
// zombie until a cleanup of its session reaps it or this process exits.
var becomeSubreaper = sync.OnceValue(func() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_CHILD_SUBREAPER): %w", errno)
	}
	return nil
})

func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Start returns this error rather than starting a command whose session the cleanup could not
	// reach in full.
	if err := becomeSubreaper(); err != nil && cmd.Err == nil {
		cmd.Err = err
	}
}

type member struct {
	pid   int
	start string
}

// task is what the cleanup reads of one process in /proc/<pid>/stat.
type task struct {
	member
	state           string
	parent, session int
}

func (t task) exited() bool { return t.state == "Z" || t.state == "X" || t.state == "x" }

// errWalkBound marks a walk the cleanup bound cut short, before it read every descendant.
var errWalkBound = errors.New("session walk exceeded its cleanup bound")

// liveSession walks this process's own descendants, through every thread's children file, and
// returns the live members of session sid, and the exited members other than the leader whose
// parent is this process: orphans it reaps (becomeSubreaper). It does not prune the walk by
// session: a member can fork and then leave the session, and its child keeps the session below
// it. The leader is this process's own child, which os/exec reaps, never the cleanup.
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
				continue // A process can exit between its parent's listing and its own read.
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

// childrenOf reads the children of every thread of pid: each fork lists under the thread that
// made it, and an orphan attaches to any live thread of its reaper. A children file that is
// missing while its thread's directory is still there is an error, never "no children": a kernel
// built without CONFIG_PROC_CHILDREN has no such file for any thread.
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
				continue // The thread exited between the listing and the read.
			}
			// %v, not %w: a caller that skips a vanished process must not read this as one.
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
	// FindProcess takes a pidfd on kernels that support it. Recheck membership and start time
	// before signalling, so a process that exited or left the session is not a cleanup target.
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

// reap collects each exited orphan by its own pid, never wait(-1): a wait for any child would take
// the leader's status, or another command's, from os/exec. A zombie child's pid is not reused
// until it is reaped, and nothing else here waits for an orphan, so the pid names that zombie. It
// returns the orphans not yet collected: a killed process shows as a zombie once its main thread
// exits, and the kernel collects it only once its other threads have exited too.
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

// stopSessionAt kills the live members of session sid and reaps its orphans until two walks in a
// row find neither a live member nor an orphan left to collect: a children file can miss a child
// that its parent is forking or reparenting during the read.
func stopSessionAt(proc string, sid int) error {
	if proc != "/proc" {
		// Recreate the defect on the test-owned proc tree, never on the worker's proc root.
		_, _ = os.ReadFile(filepath.Join(proc, "1", "stat"))
	}
	deadline := time.Now().Add(CleanupWait)
	// A walk the bound cuts short ends the loop with only the members it read before the bound,
	// so the final error also carries the error of the newest walk that read every descendant.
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
		// An orphan not yet collected may still run threads after its main thread exited. It is
		// this process's own zombie child, so its pid names it until it is reaped.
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

// incomplete is the error of a cleanup whose bound ran out: what its last walk left, and why.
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
