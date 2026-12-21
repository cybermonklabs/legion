//go:build linux

package runnerserver

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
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

// endRun ends each process of a run but the warm Bazel servers and their descendants, and reaps
// each exited child of this process that no wait of the runner's holds: the processes it killed,
// and those the run left that had exited already.
//
// A process of the run is one that carries tracking, the run's RUNNER_TRACKING_ID entry, in its
// environment, and, where the staging user is another user than the server's, each process of
// that user's id, uid, but those of the run in flight beside this one: each that carries that
// run's entry, other, and each command the runner still waits for, with its descendants. The
// staging's code can start a process with no environment, which the tracking id alone misses.
// uid is -1 where the staging user is the server's own, whose other processes are no run's.
//
// servers names the pid file of each client's server by the client's output base. The staging
// user writes those files, so a process one names is kept only as Bazel's server: it runs a file
// of the server's under the install directory of outputUserRoot, where Bazel extracts the JDK its
// server runs on, with that output base on its command line.
//
// It returns only once each process it killed has exited and, where that process is a child of
// this one, is reaped. It reaps once, at the run's end, and never between, since a reaper that
// took any exited child would take the exits of children the runner's process starts and waits
// for outside its runs.
func endRun(tracking, other string, servers map[string]string, outputUserRoot string, uid int) error {
	self := os.Getpid()
	// The guard stays held from the read of the processes to the kills: a command the runner
	// started between them would be read as none it waits for.
	children.mu.Lock()
	procs, err := processes()
	if err != nil {
		children.mu.Unlock()
		return err
	}
	kept := descendants(procs, warmServers(servers, outputUserRoot))
	beside := descendants(procs, slices.Collect(maps.Keys(children.pids)))
	var ended []int
	var refused error
	for pid := range procs {
		if pid == self || kept[pid] {
			continue
		}
		environ := environOf(pid)
		if !carries(environ, tracking) && (uid < 0 || beside[pid] || carries(environ, other) || uidOf(pid) != uid) {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			refused = errors.Join(refused, fmt.Errorf("end process %d of the run: %w", pid, err))
			continue
		}
		ended = append(ended, pid)
	}
	children.mu.Unlock()
	deadline := time.Now().Add(endWithin)
	for {
		procs, err := processes()
		if err != nil {
			return errors.Join(refused, err)
		}
		var left []int
		for _, pid := range ended {
			if p, ok := procs[pid]; ok && p.state != 'Z' {
				left = append(left, pid)
			}
		}
		// The reap follows the read of the states: a process that exits after a reap and before
		// that read is read as exited, and only a later reap takes it.
		if err := children.reap(self); err != nil {
			return errors.Join(refused, err)
		}
		if len(left) == 0 {
			return refused
		}
		if time.Now().After(deadline) {
			return errors.Join(refused, fmt.Errorf("processes %v of the run had not exited %s after a kill", left, endWithin))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// descendants is each of roots and each process procs shows descending from one of them.
func descendants(procs map[int]process, roots []int) map[int]bool {
	in := map[int]bool{}
	for _, pid := range roots {
		in[pid] = true
	}
	for grew := true; grew; {
		grew = false
		for pid, p := range procs {
			if !in[pid] && in[p.ppid] {
				in[pid], grew = true, true
			}
		}
	}
	return in
}

// warmServers is the pid of each client's Bazel server, by the pid files servers names by output
// base: the process a pid file names, where it runs a file of the server's under the install
// directory of outputUserRoot, with that output base on its command line.
func warmServers(servers map[string]string, outputUserRoot string) []int {
	installs := filepath.Join(outputUserRoot, "install")
	if resolved, err := filepath.EvalSymlinks(installs); err == nil {
		installs = resolved
	}
	var out []int
	for outputBase, pidFile := range servers {
		pid, ok := pidIn(pidFile)
		if !ok {
			continue
		}
		exe := filepath.Join("/proc", strconv.Itoa(pid), "exe")
		target, err := os.Readlink(exe)
		if err != nil || !strings.HasPrefix(target, installs+string(filepath.Separator)) {
			continue
		}
		// The staging user can write a file under the install directory too, such as a lock file
		// Bazel's server opens there; only the server's extraction is the server's own file.
		info, err := os.Stat(exe)
		if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			continue
		}
		if runsOn(pid, outputBase) {
			out = append(out, pid)
		}
	}
	return out
}

// pidIn is the pid a server's pid file holds. The staging user writes that file, so it is read
// only where it is a regular file: a link to a terminal or a FIFO in its place would hold the read.
func pidIn(path string) (int, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return 0, false
	}
	data, err := io.ReadAll(io.LimitReader(f, 32))
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid, err == nil && pid > 0
}

// runsOn says the command line of process pid holds --output_base=outputBase, which Bazel's
// client gives its server, with the output base as named or with its links resolved.
func runsOn(pid int, outputBase string) bool {
	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	want := []string{"--output_base=" + outputBase}
	if resolved, err := filepath.EvalSymlinks(outputBase); err == nil && resolved != outputBase {
		want = append(want, "--output_base="+resolved)
	}
	for arg := range bytes.SplitSeq(cmdline, []byte{0}) {
		if slices.Contains(want, string(arg)) {
			return true
		}
	}
	return false
}

// environOf is the environment of process pid, nil where it cannot be read.
func environOf(pid int) []byte {
	environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil {
		return nil
	}
	return environ
}

// carries says environ holds entry. An empty entry names no run, and no environment carries it.
func carries(environ []byte, entry string) bool {
	if entry == "" {
		return false
	}
	for v := range bytes.SplitSeq(environ, []byte{0}) {
		if string(v) == entry {
			return true
		}
	}
	return false
}

// uidOf is the real user id of process pid, -1 where it cannot be read.
func uidOf(pid int) int {
	status, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		return -1
	}
	for line := range strings.Lines(string(status)) {
		if ids, ok := strings.CutPrefix(line, "Uid:"); ok {
			if fields := strings.Fields(ids); len(fields) > 0 {
				if uid, err := strconv.Atoi(fields[0]); err == nil {
					return uid
				}
			}
			return -1
		}
	}
	return -1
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
