//go:build linux

package process

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

type member struct {
	pid   int
	start string
}

// errScanBound marks a scan the cleanup bound cut short, before it read every entry.
var errScanBound = errors.New("session scan exceeded its cleanup bound")

// liveSession reads every visible process, not just the original process group: a child may
// change its group without leaving the session. Zombies and dead tasks have already exited;
// their parents own reaping them. Quality waits only for the command it started.
func liveSession(proc string, sid int, deadline time.Time) ([]member, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return nil, err
	}
	var members []member
	var readErr error
	for _, entry := range entries {
		if !time.Now().Before(deadline) {
			return members, errors.Join(readErr, errScanBound)
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		m, live, err := sessionMember(proc, pid, sid)
		if err != nil {
			readErr = errors.Join(readErr, err)
		} else if live {
			members = append(members, m)
		}
	}
	return members, readErr
}

func sessionMember(proc string, pid, sid int) (member, bool, error) {
	fields, _, err := StatAfterComm(proc, pid)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return member{}, false, nil // A process can disappear between listing and reading it.
	}
	if err != nil {
		return member{}, false, err
	}
	if len(fields) < 20 {
		return member{}, false, fmt.Errorf("%s/%d/stat holds %d fields after comm, want at least 20", proc, pid, len(fields))
	}
	session, err := strconv.Atoi(fields[3])
	if err != nil {
		return member{}, false, fmt.Errorf("%s/%d/stat: session %q: %w", proc, pid, fields[3], err)
	}
	live := session == sid && fields[0] != "Z" && fields[0] != "X" && fields[0] != "x"
	return member{pid: pid, start: fields[19]}, live, nil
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
	current, live, err := sessionMember(proc, m.pid, sid)
	if err != nil || !live || current.start != m.start {
		return err
	}
	err = p.Kill()
	if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func stopSession(sid int) error {
	return stopSessionAt("/proc", sid)
}

func stopSessionAt(proc string, sid int) error {
	deadline := time.Now().Add(CleanupWait)
	// A scan the bound cuts short ends the loop with only the entries it read before the bound,
	// so the final error also carries the error of the newest scan that read every entry.
	var completeErr error
	for {
		members, scanErr := liveSession(proc, sid, deadline)
		if len(members) == 0 && scanErr == nil {
			return nil
		}
		if !errors.Is(scanErr, errScanBound) {
			completeErr = scanErr
		} else if completeErr != nil {
			scanErr = errors.Join(fmt.Errorf("last complete scan: %w", completeErr), scanErr)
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
		if !time.Now().Before(deadline) {
			return fmt.Errorf("session %d not observed empty of live processes within %v (%d last seen): %w", sid, CleanupWait, len(members), errors.Join(scanErr, killErr, errors.New("session cleanup incomplete")))
		}
		time.Sleep(min(pollInterval, time.Until(deadline)))
	}
}
