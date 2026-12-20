// Package procgroup starts a child process in a process group of its own, where the platform has
// them, so that the end of its context, and an end of the parent by a signal, kill the whole
// group and not the child's process alone: the tool on PATH can be a shell script that runs the
// real program as its child, and a kill of the script alone leaves that child running. It is the
// one copy of that code: the agent-secrets CLI's tracker of the children its secret forms start
// (runChild), the store test runner (gcptest.Run), cmdtest's build runner, and cmdtest's end of a
// process a test started in a group of its own (Leads) call it.
//
// A caller calls Prepare before cmd.Start, and KillLeft once cmd has been waited for; Kill ends a
// child it has not yet waited for. On Linux the child starts under a supervisor, a run of the
// caller's own binary that this package's init turns into one, which kills the child's group when
// the caller ends, by a SIGKILL too (supervise). Its parent-death signal follows the thread that
// started it, not the process, so a caller keeps that thread (runtime.LockOSThread) from Start until
// the child has been waited for.
package procgroup
