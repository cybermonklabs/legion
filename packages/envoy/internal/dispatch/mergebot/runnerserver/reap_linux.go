//go:build linux

package runnerserver

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// becomeSubreaper makes this process its descendants' child subreaper (PR_SET_CHILD_SUBREAPER), so
// a process that a run's command leaves behind when it exits is handed to this process, which ends
// it with the run, rather than to the PID namespace's init.
func becomeSubreaper() error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("make the runner its descendants' child subreaper: %w", err)
	}
	return nil
}

// children holds the pid of each command the runner starts and waits for itself, from its start
// to the end of its wait, so the reaping of a run's leftovers never takes an exit that a wait of
// the runner's reads.
var children = &childGuard{pids: map[int]int{}}

type childGuard struct {
	mu sync.Mutex
	// pids counts the holds on each pid: the kernel can give a pid whose wait has reaped it and not
	// yet released it to a new child.
	pids map[int]int
}

// run starts cmd, holding its pid until its wait has read its exit, and answers that wait.
func (g *childGuard) run(cmd *exec.Cmd) error {
	g.mu.Lock()
	err := cmd.Start()
	pid := 0
	if err == nil {
		pid = cmd.Process.Pid
		g.pids[pid]++
	}
	g.mu.Unlock()
	if err != nil {
		return err
	}
	err = cmd.Wait()
	g.mu.Lock()
	if g.pids[pid]--; g.pids[pid] <= 0 {
		delete(g.pids, pid)
	}
	g.mu.Unlock()
	return err
}

// endWithin bounds how long the end of a run waits for the processes it killed to exit.
const endWithin = 30 * time.Second

// endRun ends each process that carries tracking in its environment, the run's
// RUNNER_TRACKING_ID, but the warm Bazel servers keep names and their descendants, and reaps each
// exited child of this process that no wait of the runner's holds: the processes it killed, and
// those the run left that had exited already. It reaps once, at the run's end, and never between,
// since a reaper that took any exited child would take the exits of children the runner's process
// starts and waits for outside its runs.
func endRun(tracking string, keep []int) error {
	want := []byte(tracking)
	procs, err := processes()
	if err != nil {
		return err
	}
	kept := map[int]bool{}
	for _, pid := range keep {
		kept[pid] = true
	}
	for grew := true; grew; {
		grew = false
		for pid, p := range procs {
			if !kept[pid] && kept[p.ppid] {
				kept[pid], grew = true, true
			}
		}
	}
	self := os.Getpid()
	var ended []int
	for pid := range procs {
		if pid == self || kept[pid] {
			continue
		}
		environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
		if err != nil || !slices.ContainsFunc(bytes.Split(environ, []byte{0}), func(v []byte) bool { return bytes.Equal(v, want) }) {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("end process %d of the run: %w", pid, err)
		}
		ended = append(ended, pid)
	}
	deadline := time.Now().Add(endWithin)
	for {
		if err := children.reap(self); err != nil {
			return err
		}
		procs, err := processes()
		if err != nil {
			return err
		}
		var left []int
		for _, pid := range ended {
			if p, ok := procs[pid]; ok && p.state != 'Z' {
				left = append(left, pid)
			}
		}
		if len(left) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("processes %v of the run had not exited %s after a kill", left, endWithin)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// reap reaps each exited child of self that the guard does not hold.
func (g *childGuard) reap(self int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	procs, err := processes()
	if err != nil {
		return err
	}
	for pid, p := range procs {
		if p.ppid != self || p.state != 'Z' || g.pids[pid] > 0 {
			continue
		}
		if _, err := syscall.Wait4(pid, nil, syscall.WNOHANG, nil); err != nil && !errors.Is(err, syscall.ECHILD) {
			return fmt.Errorf("reap process %d of the run: %w", pid, err)
		}
	}
	return nil
}

type process struct {
	ppid  int
	state byte
}

// processes is each process /proc lists, with its parent and its state.
func processes() (map[int]process, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list the processes: %w", err)
	}
	out := map[int]process{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		// The command name, in parentheses, can hold spaces and parentheses: the fields after it
		// start after its last ')'.
		end := bytes.LastIndexByte(stat, ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(stat[end+1:]))
		if len(fields) < 2 || len(fields[0]) != 1 {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		out[pid] = process{ppid: ppid, state: fields[0][0]}
	}
	return out, nil
}
