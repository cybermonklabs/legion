# lib/process-tree.sh

How a live proof knows a process it started: by the pid it had when it started, read from what started it, and by the program the kernel records it runs (`/proc/<pid>/exe`), never by a walk of the machine's `/proc` for its name, its command line or its working directory.
On a devbox at load 469 one such walk of 29,613 entries took 504 s; every other Oh My Pi there runs under the same name, its own daemon broker child among them; an `omp_invocation`, a wrapper or `exec -a` gives `argv[0]` any name;
and an entry read through `tr | grep -q` under `pipefail` reads as absent whenever grep stops before tr has written the rest, which missed 2 to 4 reads in 100 of a devbox's own environment and every read of one with a mebibyte after the variable.
[`lib/rig.sh`](./rig.md#librigsh) and [`lib/live-rig.sh`](./live-rig.md#liblive-rigsh) source it, [`lib/leftovers.sh`](./leftovers.md#libleftoverssh) sources it when no script has, and `packages/dispatch/e2e/acceptance/replace-blocks.sh` sources it on its own.
It needs nothing of its caller's.
The process sweep checks only this user's PID directories, and does not take an unreadable environment for a clean result when the process belongs to the run.
Set `procs_naming_report_other_users=1` to list excluded PIDs on standard error as `not this run's (other user)`.
The run's child subreaper distinguishes an unrelated login from its own children, including children that start new process groups.
Its walks of every process (`procs_naming`) read `${proc_root:-/proc}` ([`lib/proc-root.ts`](./proc-root.md#libproc-rootts)) and hand the environments this user may read to `grep` through `xargs` in calls that fit ARG_MAX, each call's `grep` under a `sh` of its own that turns its no match (exit 1) into 0 and says so itself when `grep` failed and printed nothing, so xargs's 123 always means a `grep` error and every failed call leaves a line of its own, and [`lib/rig.sh`](./rig.md#librigsh)'s `listening_holders` and [`lib/leftovers.sh`](./leftovers.md#libleftoverssh)'s `refuse_leftovers` hand them to `find` on stdin (`-files0-from -`), which needs GNU findutils 4.9 or later: on an older `find` (4.8, Ubuntu 22.04's) both always exit 2.
All three read their reader's stderr with `proc_walk_complaint ERRFILE PROC`, which prints its first line that is neither an entry of PROC this user may not read nor one whose process ended during the walk (for an environment, `No such file or directory` before its open or `No such process` during it), and fails when there is none.
An environment of this user's that the kernel keeps from this user (a process not dumpable, a zombie, or a process that is exiting: `/proc/<pid>` is this user's and its `environ` root's), or that `grep` could not read after the shell's test passed it, is judged by `unread_may_carry PID SHELL_START ANCESTOR…`: `procs_naming` names it and fails with 2, since it may carry the run's mark, unless it runs nothing (a zombie or one being reaped, state Z or X, or one that is exiting: a killed process frees its memory before it becomes a zombie, for about 1.2 s at 3 GiB, while its state still reads R and its size, field 23 of its stat, reads 0, which `sizes_shown` holds to a kernel that shows sizes), started before the walking shell (`$$`, the run's own), has a line of parents that reaches a process other than pid 1 whose parent reads 0 (one that `kubectl exec` or `docker exec` put in from outside the pid namespace) before it reaches that shell or a process older than it, or has, as the first of its parents older than that shell, a process that is none of that shell's own parents and no init of a pid namespace (another session's process, such as a login session that tailscaled or sshd started); one whose line of parents reaches the walking shell itself may carry the mark, whatever is above that shell.
The shell's line of parents is read to its top, each parent held to its pid and start; one it cannot read to the top, as when a parent ends during the read, makes `procs_naming` say so and fail with 2.
An older parent that is the init of another pid namespace (its NSpid ends in 1, and its pid here is not 1) counts, in both judgments, as the reaper of the run's orphans only where this user may read its namespace links (`/proc/<pid>/ns/pid`, `ns_init_adopts`).
The kernel shows those links only to a process that may inspect that init (`ptrace_may_access`, as entering its namespace needs): one whose fsuid and fsgid equal the init's real, effective and saved uid and gid while the init is dumpable, or one with `CAP_SYS_PTRACE` in the init's user namespace.
So a rootful container's `docker-init`, whose links this user cannot read, adopts only what the container runtime starts there (`docker exec`), with the environment the runtime gives it, which holds the run's mark only where a caller copies it in by name (`docker exec -e LEGION_E2E_RUN`; no script here does), and a not-dumpable process another session leaves under it does not fail the walk.
A container whose init runs with this user's uid and gid both (`docker run -u <uid>:<gid>`) still counts, and such a process there still fails the walk with 2; `-u <uid>` alone gives the init gid 0 where the image's `/etc/passwd` has no entry for that uid, and that init's links stay hidden.
The walk judges only from a shell in the pid namespace `/proc` shows: from a shell below it (its own NSpid names more than one pid, as after `nsenter --pid` without its `/proc`), where `$$` is another process's number in `/proc`, `procs_naming` says so and fails with 2.
The stage proofs that walk (`claude-backend-tmux.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh` and `live-rig-smoke.sh`), the cast recorder, `packages/pi-legion/scripts/skill-scenarios/rig.sh`'s `run`, `batch`, `batch-scored` and `live-read` commands, and the capture script of `controller-p0-run.test.ts`'s T37 source [`lib/subreaper.sh`](./subreaper.md#libsubreapersh-and-libsubreaperpy), which runs each again in its own process under `lib/subreaper.py`: its shell is then a child subreaper, named in `LEGION_E2E_SUBREAPER`, and every process the run starts stays below it for its whole life, its orphans included.
From such a shell `procs_naming` judges this user's unreadable environments by `run_descendant PID SHELL_START` in place of `unread_may_carry`: one may carry the run's mark only when its line of parents reaches the shell itself, or the init of another pid namespace (which adopts the orphans of a process the run started there, however far above it the subreaper is), before a process older than the shell, so a process another session leaves under pid 1 or a reaper above the shell during the run, which `unread_may_carry` cannot tell from one of the run's, does not fail the walk.
A box whose `python3` does not answer runs the proof as it is, and the walk judges by `unread_may_carry`.
A process `grep` matched, and one whose read by `grep` may have fallen inside an exec (the bound where its environment starts, `env_start` of `/proc/<pid>/stat`, read 0, moved, or read while `start_code` still read 0, between a read before and one after `grep`), is read whole between two reads of its bounds (`exec_state`), and the read decides only when both show the same bounds, set, and the exec done: a read of `/proc/<pid>/environ` reads the memory the process had at the open, and one across an exec comes back empty or cut short; and an exec sets the bounds equal for a moment, before it counts the variables, and sets `start_code` only after that.
Each call's two reads of the bounds and their comparison are `awk`'s; an `awk` that fails leaves the call no list of the entries an exec met, so the call says which read failed and fails as a call whose `grep` failed does, and the walk fails with 2.
While it is inside one exec (its bounds 0 or its `start_code` not yet set) it is waited for, whatever the walk's bound and its lineage, since every exec ends; only one held inside one exec for `procs_naming_hold_seconds` (300 s) makes `procs_naming` say so and go on to the next process, never pass.
The sweep checks each process the walk named once more before it stops it (`freeze_if`'s check, in `kill_held`), with `held_names_dir`, a read of its environment within one exec as the walk's are; a check that cannot make one says why, and the sweep leaves that process running and fails with 2, never passes it as unmarked.
Each read of that check, like each of the walk's, starts with an open of the environment, so a process this user may no longer inspect, whose stat then shows its bounds as 0, is told by the open and not waited for as one inside an exec.
A process whose execs come faster than a read (its bounds moved during each) is read again every 10 ms up to the walk's bound, `procs_naming_exec_seconds` (10 s), for every such process together.
Past that bound, one `grep` did not match is judged as this user's unreadable environments are (`naming_may_carry`), and one that cannot carry the run's mark is passed; for any other `procs_naming` says so and goes on to the next.
Where the kernel shows none of these fields, as gVisor shows them all as 0 (`bounds_shown`, from the walking shell's own), the walk takes each read of a `grep` match as it comes and flags no other entry.
A walk or a read that cannot see the processes it reads says why and fails with 2, never reads as none: a proc root that lists no process, an `xargs` or a `find` a signal ended, an unreadable `/proc/net/tcp`, and a Linux `/proc` with no `self` (an empty tmpfs mounted there, `proc_unreadable`), where `proc_children`, `proc_descendants`, `stop_tree`, `kill_frozen`, `kill_held` and the sweep fail with 2.
Each such failure `procs_naming` meets once `grep` has run (a complaint other than an unreadable or ended entry, a process held past the hold, one past the bound, an unread environment that may carry the run's mark, a line of parents it could not read to its end) is said where it is met: the walk goes on, prints every process it named, and then fails with 2, so the sweep (`stop_walked`) still ends each of them.
One it meets before it reads (an empty DIR, a shell in a pid namespace below the one `/proc` shows, a proc root that lists no environment this user may read, no directory to keep `grep`'s complaints in) makes it fail with 2 at once, having printed nothing.
Each walk's substitution exits with its reader's own status by name (`|| exit "$?"`): in bash 5.2 a bare `exit` in a process or command substitution that a trap runs exits with the status from before the trap (a `( … )` subshell keeps its own), so inside a teardown's `EXIT` trap a reader that failed read 0 after a run that passed, and one that met only an ended entry read 1 after a run that failed.
`procs_naming` captures its reader through a command substitution, whose assignment returns that status, rather than a process substitution followed by `wait "$!"`, which bash 5.2 can answer with -1.
A teardown takes its sweep's 2 as a failed teardown: the `EXIT` traps of `claude-backend-tmux.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh` and the cast recorder, which run `stop_marked_processes`, and the skill-scenario rig's `stop_run` and `stop_batch`, which run `stop_env_processes` (which fails with 2 where its walk or `kill_held` did), say so, go on with the rest of the teardown, and then exit non-zero, 1 where the run had passed and the run's own status otherwise; a proof whose run had passed ends on its FAIL line naming the check `process-sweep`, not on its PASS line.
`live-rig-smoke.sh`'s `EXIT` trap (`live_rig_cleanup`) follows the same rule for its final `stop_marked_processes`: a failed sweep is diagnosed, the remaining cleanup runs, and an otherwise successful run fails at `process-sweep`, while an existing non-zero status is kept.
Its earlier `teardown` check also fails when its walk returns 2 (`live_rig_leftovers`, [`lib/live-rig.sh`](./live-rig.md#liblive-rigsh)).

```sh
. "$root/scripts/e2e/lib/process-tree.sh"     # sourced, never run
```

- `proc_parent PID`, `proc_group PID`, `proc_children PID`

  print PID's parent, its process group, and each of its children, one a line, from that process's own `/proc/PID/stat` (read whole and past its last `) `, since a command name may hold both and a newline) and every thread's `/proc/PID/task/*/children`.
  None reads every process of the machine, as procps-ng's `ps -p` and `pgrep -P` do: one `ps -o args= -p PID` opened `/proc/<pid>/stat` 12,564 times at about 13,000 processes.
  Each prints nothing, and succeeds, for a process that is gone, so a caller under `set -e` may assign its answer bare; a host with no `/proc` asks `ps` and `pgrep`.
  [`signalable`](#libprocess-treesh), `stop_tree` (below), `stop_pid` (below), the skill-scenario rig's `stop_env_processes` and `replace-blocks.sh` (`proc_group`, for its own shell's group and its Dispatch instance's) use them.
  `proc_children` asks `pgrep` as well where a process's `task/<tid>/children` file is missing (a kernel built without `CONFIG_PROC_CHILDREN`), so `stop_tree` never leaves the children of such a process running, and fails with 2 on a `pgrep` that exits above 1 and on a `/proc` that cannot be read

- `proc_start PID`

  prints PID's start time, field 22 of `/proc/PID/stat`, which the kernel sets at the fork and exec keeps, and nothing for a process that is gone, a zombie (Z) or one being reaped (X) included:
  a pid and its start name one process even once the kernel has given the pid to another

- `record_start PID`, `record_pid_file FILE VAR`, `stop_pid PID`, `signal_group PID SIGNAL`

  `record_start` records PID's start time in `started_at`, read where the run learns the pid (right after its `&`, or from its own pid file), and fails for a pid with no live process.
  `record_pid_file` reads the pid and start a process wrote of itself before it ran (`record_pid_sh`) into VAR and `started_at`, so a read made late, in a cleanup after the process ended, still holds the pid to that process's start; the broker walkthrough rig reads its helper's pid with it.
  `stop_pid` sends TERM, then KILL after 10 s, and `signal_group` sends SIGNAL to the group PID leads, each through `freeze_if` held to that recorded start, so a pid whose process ended and passed to another since gets no signal; a pid with no recorded start is named and left alone, and one recorded `gone`, whose process ended before its start was read, is left alone with no word.
  A leader that has gone takes its group's signal with it: a `signal_group` after `stop_pid` of the same leader sends nothing.
  The Envoy session-states `stop_agent` reads its agent's descendants while the agent is held stopped and ends each that outlives the TERM by its start (`kill_held`), since Claude Code's mid-run stop is followed by a `--resume` of the same session id; otherwise a member that outlived its leader is the run's sweep's (`stop_marked_processes`), which the Envoy session-states and clean-session-stop cleanups run.
  `lib/unread-proc.test.ts` holds `stop_pid` and `signal_group` with a start that is not the process's own where the host has perl, since `ownGroup`'s perl starts that process; a host without perl skips that row by name outside CI and fails it by name under `GITHUB_ACTIONS`.
  It also holds them with a pid recorded `gone` and `stop_agent` with a member that ignores TERM.
  `lib/unread-proc-sudo.test.ts` holds `stop_pid` with a daemon that ended and a stranger that took its pid, in a PID namespace whose `pid_max` is 2400.
  That row runs only on Linux 6.14 or later, where a pid namespace's `pid_max` is its own: on an older kernel the write would set the host's, so there it is skipped by that name outside CI and failed by name under `GITHUB_ACTIONS`; and the row fails if the host's `pid_max` ever moves across it, naming the value it read, the restore's exit status and stderr, and the value it reads after the restore

- `signalable PID`

  is whether PID can name one process the run started, refusing with a printed line 0 however spelled, 1, a negative or non-numeric value, the calling shell and its process group's leader

- `stop_tree PID [PARENT]`, `proc_descendants PID [START]`, `kill_frozen PID`, `kill_held DIR NAME…`, `stop_walked WHO DIR WALK NAME…`

  `stop_tree` stops a background loop with every process under it:
  it freezes the loop, stops each child the same way, then kills the loop, so the `kubectl`, `jq` or `sleep` the loop was waiting on goes with it.
  It signals a pid only while its parent is PARENT (default the calling shell), so a pid the watcher left and another process reused is never hit, and refuses the same pids `stop_pid` does:
  `kill -STOP 0` would freeze the whole driver and a later `kill -KILL 0` end it.
  It and the refusal read only the `/proc` entries of the processes they ask about (`proc_parent`, `proc_group` and `proc_children`), never every process of the machine as `ps -p` and `pgrep -P` do.
  `proc_descendants` prints `PID START` for every process below PID, each parent held to its process and not to its pid: with START, the parent's start must read START before its children are read and again after each child's parent check, and each child, taken only while its parent is that pid and its start reads the same before and after the check, has its own children walked held to its start; so a stranger that took a reaped pid under a running parent, and the stranger's children, are left out.
  `kill_frozen` ends a process a caller has stopped and held to its start and its mark (`freeze_if … STOP`) with every process under it, each child through `stop_tree` held to it as the parent, without reading its own parent again: a parent that exits after the freeze cannot leave it stopped and alive.
  `kill_held` reads `PID START` lines on stdin and ends each through `freeze_if … STOP` and `kill_frozen` while it is still that process and still carries one of the NAMEs under DIR.
  `stop_walked` is a sweep: it runs `WALK DIR` and ends with `kill_held` every process the walk printed, whatever the walk's status.
  When the walk failed, it says so as WHO and fails with 2.
  It also fails with 2 where `kill_held` did, but adds no WHO line to the reason the helpers printed.
  The run's sweep (`stop_marked_processes`) and the skill-scenario rig's `stop_env_processes` are each one call of it, so the sweep and its loop are written once

- `incarnation_pid INCARNATION`

  prints the pid of a tmux claim's locator incarnation `<pid>:<start ticks>` while that pid is still the process that started at those ticks, and refuses a malformed incarnation, an ended process and a reused pid.
  Every rig that reads a pane from a claim's locator reads it through this, never through the pid before the colon alone

- `freeze_if PID START SIGNAL [CHECK…]`

  reads PID's start and runs `CHECK… PID` before it sends anything, and sends nothing to a pid that fails either; then it stops PID, reads both again, sends SIGNAL, and thaws it after any signal but KILL and STOP.
  On a mismatch at the second read it thaws PID only when its own SIGSTOP stopped it: a process that was stopped already stays stopped.
  If CHECK returns 2 at either check, it returns 2 without sending the requested SIGNAL.
  When the second CHECK returns 2, it thaws PID only when its own SIGSTOP stopped it.
  A stopped process cannot end and hand its pid to another between the check and the signal

- `process_args PID ARRAY`

  reads PID's command line whole into ARRAY, in the calling shell, with no pipe between the read and the check.
  It fails when the command line cannot be read or holds no argument

- `process_environ PID ARRAY`, `env_of PID NAME`, `env_has PID NAME`, `environ_laid_out PID`

  `process_environ` reads PID's environment whole into ARRAY, as `process_args` reads its command line, and fails when it cannot be read or is empty.
  `env_of` prints every value the environment gives NAME, one a line, and `env_has` is whether it names NAME, an empty value (`NAME=`) included; each fails with 1 when the environment holds no NAME and with 2 when it cannot be read or is empty, so a check that a variable is absent holds only on 1.
  `environ_laid_out` is whether PID's environment holds a variable yet, which a caller that found PID by its program waits on: `/proc/PID/exe` names the program an exec starts before the kernel lays out its environment.
  Each turns xtrace off for itself, so a run under `bash -x` writes no value of the environment into its transcript.
  [`pane-environment-tmux.sh`](../pane-environment-tmux.md#pane-environment-tmuxsh) reads a pane's environment with them

- `names_dir DIR NAME… PID`, `procs_naming DIR NAME…`

  are whether PID's environment gives one of the NAMEs the value DIR or a path under it, and `PID START` for every process of this user whose environment does (one `grep` per `xargs` batch over the readable environments, then each match read whole).
  `procs_naming` fails with 2, once it has printed every process it did name, when the walk could not read the machine: a `grep` complaint other than an unreadable or ended entry, a `grep` that failed and said nothing, or an environment of this user's it could not read of a process that may carry the run's mark (`unread_may_carry`, or `run_descendant` from a shell that is a child subreaper).
  When there is no environment this user may read, it fails with 2 at once, having printed no process.
  Both refuse an empty DIR with 2: `NAME=` followed by any absolute path would match it.
  `names_dir` turns xtrace off for itself (`local -; set +x`), so a run under `bash -x` writes none of the environment's values into its transcript

- `marked_processes DIR`, `stop_marked_processes DIR`

  are a stage proof's run's own processes and its sweep: each process that carries `LEGION_E2E_RUN=DIR`, which the run exports after its transcript starts and which each proof that starts a tmux daemon names in its `runtime.tmux.pane_env`, since a pane inherits the daemon's environment less every `LEGION_*` name (`PaneEnvironment`, `packages/daemon/internal/runtime/tmux/environment.go`).
  `marked_processes` refuses an empty DIR and a run that has not marked itself.
  `stop_marked_processes` stops each through `freeze_if`, so a pid that passed to another process since gets no signal, and then ends it with everything under it (`kill_frozen`), so a child that cleared its environment goes with it.
  A walk that could not read every process still prints every process of the run it named, and `stop_marked_processes`, one call of `stop_walked`, ends each of them before it says so and fails with 2, so a process the walk could not read leaves no other running; the skill-scenario rig's `stop_env_processes`, the same call over its own walk, does the same.
  Every stage proof's sweep is this one, and a start that gives its program exactly the settings it names (`env -i`, or a `--setting` list of `start_held`, `start_kept` and `start_with_settings`) names `LEGION_E2E_RUN` itself.
  A fork of the driver that execs nothing, a background subshell or function such as a `pane_watcher`, carries the driver's environment from the driver's own exec, without the mark, so no sweep sees it: each is stopped by the pid it had when it started (the list is in `run_marks`'s comment)

- `proc_describe PID…`

  prints one line for each PID that runs, with its parent, process group, session, start time (from `/proc/stat`'s `btime`) and command line, the fields of `ps -o pid,ppid,pgid,sid,lstart,args -p`, and nothing for one that has ended.
  The live rig's teardown names each process a run left with it (`live_rig_leftovers`, [`lib/live-rig.sh`](./live-rig.md#liblive-rigsh))

- `record_pid_sh`

  the POSIX sh a tmux pane's command runs as `sh -c "$record_pid_sh" record-pid FILE COMMAND…`:
  it writes its own pid and start time to FILE through a rename and execs COMMAND, so FILE names COMMAND's own process.

- `launched PID EXE…`

  prints the one process below PID that runs one of the EXEs, going below no process that does: below a pane whose shell exec'd `legion worker-shim`, the agent past that shim and any `mise x` that execs, whatever helper the shim runs beside it (agent-secrets' keygen and renew).
  It refuses none and more than one, naming them, and on none it names each process it passed and the program it runs.
  The Claude Code backend and the clean-session-stop proofs find their agents with it

- `child_of PID`

  prints PID's one child, refusing none and more than one

- `child_running PID EXE`

  prints the one child of PID itself that runs EXE, refusing none and more than one:
  a Claude Code pane's `legion claude-bridge` is the child of the worker-shim the pane's shell exec'd, not a grandchild below a surviving shell.
  The Claude Code backend proof reads a pane's backend this way before it looks for the agent, so an Oh My Pi that Claude Code runs as a tool is never taken for the agent.
  It takes Claude Code as the bridge's one child once that child runs the program the run's `claude` ends in (its own path when it is the program itself, else the first `claude` on PATH that is, which a devbox's dotfiles wrapper hands the call to), never while it is the bridge's own fork or the interpreter of any wrapper on the way

- `native_program FILE`

  prints FILE's real path, and refuses a script (`#!`) and a mise shim: a script's process runs its interpreter and a mise shim execs the version mise picks, so no process runs either by the kernel's record.
  `launched`, `child_running` and `omp_program` take their programs through it.
  The clean-session-stop proof refuses an Oh My Pi named in `LEGION_E2E_OMP_PATH` that is either, and with it unset takes the first `omp` on PATH that is neither, as a devbox's own omp wrapper takes the first `omp` on PATH that is no wrapper

- `first_native NAME`

  prints the first `NAME` on PATH that `native_program` takes, each `type -ap` line a whole path, spaces and all, and fails naming each candidate it passed.
  The clean-session-stop proof's default Oh My Pi and the Claude Code backend proof's Claude Code for a wrapper `claude` are found with it

- `omp_program PIN`

  prints the program a Legion process this shell starts runs for `omp_invocation: mise x PIN -- omp`: `LEGION_OMP_PATH`'s real path when it is set, since it outranks the invocation, and PIN's own `bin/omp` otherwise
