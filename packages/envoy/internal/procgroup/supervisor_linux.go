//go:build linux

package procgroup

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
)

// supervisorArg marks a run of this program's own binary as the supervisor of one child
// (supervise, runSupervisor). After this binary's name and the marker come the child's path and
// its original arguments, its own name first.
const supervisorArg = "--envoy-procgroup-supervisor"

// selfExe names this process's own executable, which supervise starts again as the child's
// supervisor: the file the process runs, even where its path now names another file, as it does
// once the binary is replaced while a child runs.
const selfExe = "/proc/self/exe"

// supervise makes cmd start this program's own binary as the supervisor of the child cmd names,
// and reports whether it did. The supervisor leads the child's process group, starts the child in
// it and ends as the child ends (runSupervisor). Where the parent ends by a SIGKILL, which runs
// none of its code, the kernel sends the supervisor the parent-death signal it starts with
// (procAttr), and the supervisor kills the whole group: the child, whatever the child started in
// it, and itself. The child alone cannot be trusted with that signal: the kernel clears it at the
// exec of a setuid or file-capability launcher, such as a snap install's /snap/bin/gcloud
// (snap-confine), and such a child ran on until it ended by itself; the supervisor, this same
// binary, is neither. The child still carries a parent-death signal of its own, SIGKILL, which
// reaches it when the supervisor ends, so a child that a launcher moves into a session or process
// group of its own (setsid, setpgid) without a fork ends too, unless that launcher's exec also
// clears the signal. The group is the supervisor's, so the kills at the end of the context, at a
// signal the parent handles and after the wait (Kill, KillLeft) reach the child as before.
// cmd.Path becomes selfExe, and cmd.Args carry the supervisor prefix followed by the child's
// original arguments. cmd.Env stays unchanged: exec.Cmd inherits the environment when it is nil.
// It leaves cmd as it is, and reports false, for a child that cannot be found (cmd.Err, which Start
// then answers) and where /proc does not name this binary: the child then carries SIGKILL as its
// parent-death signal itself. A child the supervisor cannot start ends the supervisor with status
// 127, its reason on the supervisor's standard error, which is the child's.
func supervise(cmd *exec.Cmd) bool {
	if cmd.Err != nil || cmd.Path == "" {
		return false
	}
	if _, err := os.Stat(selfExe); err != nil {
		return false
	}
	args := make([]string, 3+max(1, len(cmd.Args)))
	args[0], args[1], args[2] = selfExe, supervisorArg, cmd.Path
	if len(cmd.Args) == 0 {
		args[3] = cmd.Path
	} else {
		copy(args[3:], cmd.Args)
	}
	cmd.Args = args
	cmd.Path = selfExe
	return true
}

// A run of this program's binary as a supervisor does that and nothing else, before the program's
// own main, or its tests' TestMain, can run: in every binary that imports this package, which are
// the binaries whose children Prepare starts. It is one only where it also leads its own process
// group, as Prepare starts it (procAttr). An incomplete prefix or one in an ordinary run makes
// no supervisor of it, whose SIGTERM would then kill its caller's group.
func init() {
	if len(os.Args) < 4 || os.Args[0] != selfExe || os.Args[1] != supervisorArg || os.Args[2] == "" || syscall.Getpgrp() != os.Getpid() {
		return
	}
	os.Exit(runSupervisor(os.Args[2], os.Args[3:]))
}

// runSupervisor is a supervisor's whole run (supervise): it starts path, with args as its
// arguments, its own name first, in the supervisor's process group, with the supervisor's standard
// input, output and error and SIGKILL as its parent-death signal, and waits for it. On SIGTERM,
// the parent-death signal its parent left it, it kills its group with SIGKILL, itself included,
// and its own end sends the child its signal, which reaches a child that has left the group too.
// Otherwise it answers the child's exit status, or 128 plus the number of the signal that ended the
// child, as a shell reports one; it does not end by that signal itself, which its own runtime may
// handle. A child it cannot start answers 127, its reason on the standard error.
func runSupervisor(path string, args []string) int {
	parentGone := make(chan os.Signal, 1)
	signal.Notify(parentGone, syscall.SIGTERM)
	// The child's parent-death signal follows the thread that starts it, not this process, so that
	// thread must not end while the child runs. Run from init, as it is, this run is on the main
	// thread already, which the Go runtime keeps locked through init and never ends; the lock
	// keeps it so should the call move out of init.
	runtime.LockOSThread()
	child := &exec.Cmd{
		Path:        path,
		Args:        args,
		Stdin:       os.Stdin,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		SysProcAttr: &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL},
	}
	if err := child.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "procgroup: start %s under its supervisor: %v\n", path, err)
		return 127
	}
	waited := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(waited)
	}()
	select {
	case <-parentGone:
		_ = syscall.Kill(0, syscall.SIGKILL)
		select {}
	case <-waited:
	}
	if status, ok := child.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return child.ProcessState.ExitCode()
}
