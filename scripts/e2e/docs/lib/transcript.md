# lib/transcript.sh

The stage proof's transcript.
`claude-backend-tmux.sh`, `shared-clone-kind.sh`, `sandbox-patch-answers-kind.sh`, `gateway-class-kind.sh`, `cache-remake-kind.sh`, `issue-pod-start-kind.sh`, `pod-update-scheduling-kind.sh` and `claude-plugin-layout-kind.sh` use it for their transcripts.

```sh
. "$root/scripts/e2e/lib/transcript.sh"     # sourced, never run
transcript_to "$evidence/transcript.log"
transcript_close                            # last, in a subshell whose parent prints after it
```

`transcript_to FILE` sends the calling shell's stdout and stderr to `FILE` as well as to whatever read stdout before.
It does this through a `tee` that ignores the signals a driver traps and SIGPIPE.
It opens `FILE` for append in the calling shell first, and returns that open's failure, which names `FILE`, before it moves either stream:
the `tee` opens `FILE` in a process of its own, whose failure no caller sees, so a run under `set -e` that could not open its transcript would otherwise go on to its PASS with none.

- A signal to the process group, a reader that goes first (a supervised launcher's own `tee`, stopped with the run), or a full disk under `FILE` each cost `tee` at most the outputs they break.
  The driver and its cleanup never fail on a write.
  Without it, a group TERM after the reader had gone would end a driver with a TERM trap before its `EXIT` trap ran:
  bash writes its `Terminated` notice for the interrupted command to the dead pipe first.

- GNU `tee` stops once every output has failed and never reopens one.
  `/dev/null`, an output that never fails, is what keeps it draining once both the reader and `FILE` have failed.

- busybox `tee` keeps writing every output and reports errors at EOF, so it picks `FILE` up again once its disk has room.
  It rejects `-p`, which is why the trap, not `-p`, carries SIGPIPE.

- The `tee` must outlive the run's sweeps, which end every process that carries the run's mark ([`marked_processes`](./process-tree.md#libprocess-treesh)).
  A caller marks its run (`export LEGION_E2E_RUN=$work`) after `transcript_to`, so the `tee`, which takes the caller's environment as it stands at the call, carries no mark, whatever `FILE` and the caller's working directory are.

`transcript_close` closes the calling shell's stdout and stderr and waits for the `tee` that `transcript_to` started there to end, which it does at EOF, once it has written every line the shell wrote.
A shell's exit waits for no process substitution, so a subshell that called `transcript_to` and then exits can leave its `tee` still writing its last lines, and its parent, whose own output goes to the same reader, can print its next line before them:
the reader's last line is then the subshell's, not the parent's verdict.
So a subshell whose parent prints after it calls `transcript_close` once it has written its last line, and then exits.
The shell has no stdout or stderr after the call.
[`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh)'s `cleanup` calls it after the run's last line, since the scripts that make that run in a subshell, or in a shell of their own, print after it.
`transcript_to` keeps the `tee`'s pid, the process substitution's `$!`, in `transcript_pid` for it.
The wait ends with the `tee` and ignores the `tee`'s status: it orders the shell's last lines before its parent's next one, and the run's PASS or FAIL line stays the verdict.
A command the shell left running with either stream holds the `tee` open, and the wait with it, until that command ends.
This holds for a shell that exits on its own.
In one that a signal (TERM, INT or HUP) ended, bash no longer counts the `tee` as its child when the `EXIT` trap runs, so the wait returns at once with status 127, and the shell's last lines can still reach the reader after its parent's next one.

`lib/transcript.test.ts` (`bun test scripts/e2e/lib`) sources the helper under `set -euo pipefail` and runs two lines after it, one on standard output and one on standard error:
a file it can open takes both, which still reach the reader, and a file whose directory does not exist, or a directory in its place, ends the run before its line on standard output, naming the file.
It also calls `transcript_to` in a subshell that prints one line, under a `tee` stand-in first on `PATH` that waits a second before it hands its input to the real `tee`, and then prints one line from the parent:
without `transcript_close` the subshell's line reaches the reader after the parent's, so a read of the output's last line takes the subshell's, and with it the parent's line is the last.
