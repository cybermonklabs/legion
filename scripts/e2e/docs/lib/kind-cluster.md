# lib/kind-cluster.sh

The pinned kind binary and the bounded commands of a throwaway kind cluster on an amd64 Linux host.
`hub-file-restart-kind.sh` sources it.

```sh
. "$root/scripts/e2e/lib/kind-cluster.sh"     # sourced, never run
```

The caller defines `note` and `fail`, which exits, and calls `kind_teardown` from its `EXIT` trap.
Each step of a caller's exit cleanup runs, also when an earlier step failed or passed its deadline:
the teardown, then the removal of its work directory.
A step that fails makes a run that had passed fail, and a run that had failed, or that a signal ended, keeps its status.
A caller that ends with [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh)'s `run_verdict` then sets its check to the step, so the `FAIL` line names what remains:
`the teardown of kind cluster NAME` or `the removal of the work directory PATH`;
a run that had failed keeps its check and status, and the step's own line names what remains.
A step reports a removal only after it has seen the thing gone.
What a cleanup reads after a failure for the evidence, such as pod lists and logs, is best effort:
a read that fails or passes its deadline is named on standard error or in its evidence file, and it changes no status.
The caller passes the status [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh)'s `run_status` gives the run, so a run a signal ended keeps the cluster's evidence as a failed run does.
`LEGION_E2E_KIND` names the kind binary when it is not on `PATH`.

A signal that comes outside any call of `kind_deadline` ends the shell through its `EXIT` trap with no trap of the library's, and each call of that cleanup would then set the call's own trap for its length.
So a script that sources the library and sets no INT or TERM trap of its own sets an empty trap for both signals, so that bash ignores them, as its exit cleanup's second step, after it reads the status.
bash 5.2 can still end such a script before its `EXIT` trap's first line when a second TERM comes outside any call:
with no trap for TERM, the first TERM starts the `EXIT` trap, and bash ends at once on a TERM that comes before the cleanup sets that empty trap (`termsig_sighandler` in bash's `sig.c`).
For `hub-file-restart-kind.sh`, without the empty trap in its cleanup, whose calls of this library already ignore a second TERM through the library's own trap:
a second TERM lost the cleanup in 5 of 5 runs during a builtin, and in none of 5 during a call.
Only a trap of the script's own closes that window, and [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh) says why a proof sets none.

Each item below names a function, then what it does.

- `kind_install WORK`

  downloads kind v0.33.0 into `WORK` and verifies its SHA-256.
  It sets `kind_bin` and the digest-pinned `kind_node_image` that the caller's `kind create cluster` uses

- `kind_k ARGS…`

  `kubectl` against the caller's `kind_kubeconfig` and `kind_context` alone, so the caller's kubeconfig and its current context are never read.
  It has no deadline of its own: a caller uses it for a call that lasts as long as its proof needs

- `kind_deadline LIMIT COMMAND…`

  runs `COMMAND` under `timeout -k 10 --verbose -- LIMIT`: past `LIMIT` seconds `timeout` sends TERM to `COMMAND`'s whole process group and, if `COMMAND` itself still runs 10 seconds later, KILL.
  The 10 seconds are the library's KILL grace; no caller sets another.
  The call then fails with the status `timeout` gives, 124 or 137, and prints `COMMAND… did not finish within LIMITs` on standard error.
  `timeout` runs in the background, in a process group of its own whose ID is its process ID, with the caller's standard input, and the shell waits for it with `wait`.
  `timeout` stops as soon as `COMMAND` itself ends, so a process that `COMMAND` started and that ignores TERM would outlive the deadline and could keep writing the call's output.
  On status 124 or 137 the call therefore sends KILL to that whole process group at once, and returns only when no process of the group still runs, so a capture reads no output that a process of the call still writes.
  That reconciliation can add up to 5 seconds, so such a call returns at most about 15 seconds after `LIMIT`.
  A group that still has a running process 5 seconds after KILL is named on standard error, and the call keeps its status.
  The call keeps `timeout`'s process ID, which is also its process group's ID, in one variable, `kind_bounded`, from which `kind_stop` takes both the process it sends TERM and the group it ends.
  bash sets `$!` in the step that starts `timeout`, before it can run a trap, and the call copies it to `kind_bounded` in the next step.
  So that a trap between those steps finds the call, the call first notes in `kind_launch` the `$!` it had before the start, and clears the note once it has copied the new one.
  bash runs a trap while `wait` waits, so an INT or TERM to the caller's process ID alone, or to its process group, runs the caller's trap at once, not at the deadline.
  A signal to the caller's process group does not reach `COMMAND`'s group, so the caller's cleanup stops the call with `kind_stop`.
  Where the calling shell has no trap for INT or TERM, and in every subshell, the call sets one for its own length that first sets an empty trap for both signals, then stops `COMMAND` the same way and exits with status 130 or 143.
  That empty trap stays set when it exits the shell, so bash ignores a second INT or TERM during the caller's exit cleanup, rather than run a second `exit` that would end the cleanup, or end the shell with status 2 while the cleanup expands a `$(…)`, as bash 5.2 can for a signal it traps.
  The `--` ends `timeout`'s options, so `timeout` and the source scan of `lib/start-settings.test.ts` both read `LIMIT` as the duration and `COMMAND` as the program, though `LIMIT` is not literal text.
  A node or container that a killed `kind` or `docker` leaves is the caller's cleanup's to remove

- `kind_capture [--stderr|--both] LIMIT COMMAND…`

  runs `kind_deadline LIMIT COMMAND…` in the calling shell with its standard output in a file of `TMPDIR`, then sets `kind_captured` to that output without its trailing newlines and returns the call's status.
  `--stderr` keeps the standard error alone and drops the standard output; `--both` keeps both.
  It sets that one variable, not one its caller names, so the source scan of `lib/start-settings.test.ts` still knows which names each call binds; the caller copies the output before its next capture.
  It is `kind_captured=$(kind_deadline LIMIT COMMAND…)` without the subshell: bash runs no trap while it reads a command substitution, so a signal to the script's process ID alone would wait for the call's deadline.
  No script runs a call of this library under a deadline in a command substitution, a pipeline or a `( … )` subshell:
  each reads `kind_captured` in its own shell after the call

- `kind_stop`

  sends TERM to the `timeout` of the call that `kind_deadline` waits for, if there is one, and waits for it to end.
  When the call has started `timeout` but not yet copied its process ID, `kind_bounded` is empty and `$!` differs from the call's note in `kind_launch`, so the stop takes `$!`;
  when the call has not started it yet, `$!` is the noted one, and there is nothing to stop.
  The two cases look alike only if the new `timeout` got the process ID of the shell's previous background command, which Linux hands out again only after it has gone round all its other free process IDs.
  `timeout` ends as soon as `COMMAND` itself ends, so the stop then sends KILL to the call's whole process group with `kind_end_group`, which ends a child that ignores TERM.
  When `kind_deadline` has already waited for `timeout`, the stop sends no TERM and ends the group alone.
  Ending the group can add up to 5 seconds to the stop, and a group that still runs then is named on standard error.
  It then removes the output file of a `kind_capture` call that did not finish.
  It clears what it read only once it is done, so a second signal whose trap stops again repeats the stop.
  `kind_teardown` calls it first

- `kind_end_group GROUP`

  sends KILL to process group `GROUP` while a process of it still runs, every tenth of a second, and returns when none runs.
  After 5 seconds it names the group on standard error and returns 1

- `kind_group_runs GROUP`

  returns 0 if a process of group `GROUP` runs, read from each process's `/proc/PID/stat`; a zombie that waits for its parent does not count

- `kind_wait PID`

  waits for `PID` and returns its status; a trap that returns does not end the wait

- `kind_k_within LIMIT ARGS…`

  `kind_k ARGS…` under `kind_deadline LIMIT`

- `kind_await_image NODE IMAGE`

  waits until the CRI of `NODE` resolves `IMAGE`, which the caller imported or tagged in the node's containerd: the CRI learns of it from containerd's events, a moment after `ctr` returns.
  It asks up to 30 times, with a second between two tries, and returns 1 when the last one fails

- `kind_teardown STATUS EVIDENCE`

  first stops, with `kind_stop`, a call that `kind_deadline` still waits for.
  It does nothing more while `kind_cluster` names no cluster.
  When `STATUS` is not 0, it writes the cluster's pods, volume claims and events to `EVIDENCE/cluster-at-failure.txt`; then it deletes the cluster.
  It deletes nothing once kind lists the cluster as gone;
  a listing that fails says neither, so the teardown names the failed listing on standard error and deletes the cluster all the same.
  A delete that fails or passes its deadline names the cluster, what kind said last and the command that deletes the cluster, and the teardown then returns 1, even where kind no longer lists the cluster.
  A delete that exits 0 is not taken as proof that the cluster is gone:
  the teardown lists kind's clusters again, under a 60-second deadline, and returns 1, naming the cluster and the command that deletes it, when kind still lists the cluster or the listing fails or passes its deadline.
  kind's whole cluster list is read before the name is matched: kind writes a line per cluster, and a lookup that killed kind before its last line would leave the cluster running as one already gone

## Deadlines

Each Docker, kind, kubectl and curl command of the functions above runs under `kind_deadline`, directly or through `kind_k_within` or `kind_capture`, with these limits in seconds, and each has the 10-second KILL grace after its limit:

- `kind_install`: 600 for the download.

- `kind_await_image`: 10 for each `crictl inspecti`.

- `kind_teardown`: 60 for `kind get clusters`, 120 for each `kubectl` read of the failure record, and 600 for `kind delete cluster`.

`kind_k` has no deadline of this library's.

A caller's exit cleanup ignores INT and TERM, so a command of it that hung would keep it from the teardown, or from its end, for good.
So every Docker and kubectl command that an exit cleanup runs, before or after the teardown, runs under `kind_deadline`, directly or through `kind_capture` or `kind_k_within`.
A command that passes its deadline is a failed step, and the cleanup goes on with the next one.
