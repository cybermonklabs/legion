# lib/prepush-strace/

The native helpers and the shared shell of the prepush strace control's two hosted proofs, [`prepush-strace-experiment.sh`](./prepush-strace-experiment.md) (Stage 1) and [`prepush-strace-control.sh`](./prepush-strace-control.md) (Stage 2).
The control forces one `PTRACE_GETSIGINFO` query of the leak guard's push recorder to fail with `ESRCH`, as upstream's `tests/getsiginfo-esrch.sh` does for strace's own `next_event` correction, inside the real consumer, `TestPushStepTrustsNoUnlistedDestination/jj_git_push/a_served_repository_the_role_lists_itself`, whose assertions it does not change.

- `launcher.c`: the recorder each causal arm names in `LEGION_PREPUSH_STRACE`.

- `supervisor.c`: the seccomp user-notification supervisor of one launch.

- `disposable.c`: the helper the overlay runs in the push's pre-push hook, before the leak guard reads git's update lines.

- `overlay.sh`: writes the control-only `go test -overlay` of `prepushTrustPrefix`.

- `common.sh`: what both entry scripts run before their first test, and their runner of one `go test`.

The scripts compile the three C files on the runner with its own gcc, `gcc -std=c11 -Wall -Wextra -Werror -O2`, with no libseccomp: raw `seccomp(2)`, a classic BPF program and the notification ioctls.

## The process tree

The rig starts its recorder as `<LEGION_PREPUSH_STRACE> -f -qq -v -e trace=execve -e signal=none -s 65535 -o <trace> <command>...`, in a process group of its own.
The launcher accepts exactly that list and refuses any other.
It reads its arm from the directory its own file is in: `inner`, the arm's recorder; `outer`, the corrected recorder; `supervisor`; and `mode`, `fault` or `nofault`.
Each launch makes a directory `launch.XXXXXX` there for `launcher.log`, `supervisor.log` and `outer.trace`.

```text
go test (the rig)
└─ launcher                     LEGION_PREPUSH_STRACE; waits for both children
   ├─ supervisor                not traced, outside the filter, stdio to supervisor.log and /dev/null
   └─ outer strace              corrected, no -f: -qq -e trace=ptrace -e signal=none -o outer.trace
      └─ launcher --filtered    no_new_privs, the filter, the listener to the supervisor
         ═exec═> inner strace   the arm's recorder, with the rig's arguments unchanged
            └─ the push         git or jj, the hook, the disposable helper and its child, legion
```

The launcher forks the supervisor first, then the outer recorder, and stays the parent of both.
It never execs a recorder itself, because a process it forked would then be a child of that recorder, whose wait for any child (`wait4(-1, __WALL)` in strace) could reap the supervisor or print `Exit of unknown pid` into the push's output.
So the supervisor is a child of neither recorder, holds none of the push's standard streams, and its lifetime is the launch's: the launcher writes to their socket once the outer recorder has exited, waits for the supervisor, and exits as the outer recorder did, which exits as the inner one did, so the rig reads the inner recorder's own status.
The supervisor is in the rig's process group, so the rig's kill of a push at its five-minute bound ends it with the rest.

The outer recorder is upstream's outer tracer: with no `-f` it traces only the one process it starts, which is the launcher again, run as `launcher --filtered FD INNER ARG...`.
That process sets `no_new_privs`, installs a filter that answers `SECCOMP_RET_USER_NOTIF` for `ptrace(PTRACE_GETSIGINFO, ...)` and allows every other call, passes the listener to the supervisor over the socket, waits for the supervisor's answer, and execs the inner recorder.
The launcher's filter, set with `no_new_privs`, covers every process of the push: the inner recorder runs under it, and every process the push starts descends from the inner recorder and inherits it.
The outer recorder and the supervisor started before the filter and are outside it, so the outer recorder's own queries are never notified.
The filter lets a call of another architecture's table through rather than read it as a ptrace or end its process.
Waits, continuation requests, `PTRACE_LISTEN` and every other ptrace request are not filtered at all: they run in the kernel as they would without the control.

## The selected query and its witness

The supervisor answers every notification with `SECCOMP_USER_NOTIF_FLAG_CONTINUE`, which runs the call in the kernel, but one.
That one is the first whose target is the pid the disposable helper's child published: the target's environment names `PREPUSH_PUSH_MARK`, the push's directory, and `disposable.pid` in that directory holds the target's pid.
In the fault mode the supervisor answers it with `-ESRCH`; in the no-fault mode it runs too.

A successful answer is not the witness.
Upstream's order is kept: the selected query fails (or runs), the outer recorder writes the query's completed line, and only then does the supervisor kill the child.
The supervisor reads `outer.trace` after each wakeup, at least every 10 ms, and once more when the launcher says the outer recorder has exited, and sends `SIGKILL` once the line `ptrace(PTRACE_GETSIGINFO, <pid>, ...) = -1 ESRCH (No such process)` (fault) or `... = 0` (no-fault) is there.
The inner recorder is single-threaded and blocked in that query while it is selected, so the first completed line after the selection that names the query is that query's own; a line with another return is a `mismatch`, and no kill follows.
It kills through a pidfd opened while the child was stopped, so a pid used again is never the one killed.
A witness line the outer recorder has not written is a missing witness: the supervisor never kills without one.
Nothing synthesizes `EIO`, a call's success or the push's failure: a base recorder's `PTRACE_LISTEN` reaches the kernel, and its real return is in `outer.trace` and in the inner recorder's diagnostics, which go to the push's own output.

`supervisor.log` holds one line for each of these, each after the realtime clock in seconds: `start`, `listener`, a `notification` line for every notification with its caller, target, answer and send result, `armed`, `witness` (with the outer recorder's line verbatim) or `mismatch`, `sigkill` with its send result, `listener-closed`, `missing-facility` and `end`.

## The disposable helper and the overlay

`bash overlay.sh REPOSITORY HELPER OUTPUT` writes a copy of `packages/daemon/internal/leakguard/prepush_kit_test.go` whose one changed line is `prepushTrustPrefix`, the shell the kits' pre-push hook runs before it starts `legion leak-check pre-push` in both pushes of the case, the original it was made from, and the overlay JSON that puts the copy in its place.
The copy's hook runs the helper first: `<helper> || exit "$?"`, and then the prefix as before.
The helper's path goes into that shell line and into a Go string unquoted, so the generator takes only a path of letters, digits and `. _ / -`.
It never runs the stand-in check the case forbids (`bazel/prepush.sh` or `check.sh`), and it refuses a source whose `prepushTrustPrefix` does not start with the line it expects exactly once.

The helper takes no argument, reads no standard input and writes nothing on success, so both pushes start the same programs with the same argument vectors and the leak guard still reads git's update lines.
In the push through the kit with the step (its PATH names no directory ending in `/stepless/bin`) it exits 0 at once.
In the push through the stepless kit, `untouched(t, without)`'s push, it forks one child that execs nothing, leaves the push's session, puts `/dev/null` on its standard streams, installs a `SIGUSR1` handler that returns, writes its pid whole to `disposable.pid` by a rename, raises `SIGUSR1`, and waits for the kill.
The parent waits for the child and writes the wait status to `records/<child pid>.status` beside its own file, which outlives the push's directory, and exits 0 only when the child died of `SIGKILL`, so the push leaves no process for `leftOf`.
If no kill comes within 60 s it kills the child itself, records that, and exits 1, which fails the pre-push hook: a missing kill is never a pass.

## The shared shell

`common.sh`'s `ps_setup` checks the tools and derives the base recipe in the scratch (`BASE_DIR`): the checkout's `bazel/tools/prepush-strace/install.sh`, its `source.json` with the `patches` list emptied (`jq '.patches = []'`), and the `.github/scripts/ci-tools.sh` the installer sources.
It refuses a checkout whose `source.json` lists no patch, writes the difference, the `source.json` lines and each listed patch, to `base-to-head.diff`, and so holds the two arms one change apart at any head.
It builds the corrected recorder with the checkout's `install.sh` and the base recorder with `BASE_DIR`'s, each into the evidence, refuses two recorders with one binary or one identity, builds the corrected recipe again into another directory and refuses a second binary that differs from the first, compiles the helpers, writes the overlay, and fixes the environment every `go test` runs with (`env -i` and the variables `test-environment.env` lists).
`ps_freeze` hashes every input the runs share before the first run, and each entry script checks the hashes again after the last.
`ps_go` runs one `go test -json` from `packages/daemon` and keeps its command, native stream, standard error, exit status and time under `runs/<name>/`; `ps_collect` moves the launches and the helper's wait status of that run beside them.
