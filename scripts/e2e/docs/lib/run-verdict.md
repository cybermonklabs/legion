# lib/run-verdict.sh

A proof's last line, and the mark it rests on: the one rule for every script here whose `EXIT` trap prints PASS.
Sourced by each of them, never run.
Every other `EXIT` trap here that prints a verdict prints FAIL only, from a mark of its own, and its script does not source the lib.
[`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh), [`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh) and [`lib/hnsw-freeze.sh`](./hnsw-freeze.md#libhnsw-freezesh) source it for the proofs that make their runs, and `burstable-kind.sh`, `controller-sweep-kind.sh`, `share-volumes-kind.sh`, `shared-clone-kind.sh`, `sandbox-patch-answers-kind.sh`, `gateway-class-kind.sh`, `cache-remake-kind.sh`, `issue-pod-start-kind.sh`, `claude-plugin-layout-kind.sh`, `hub-file-restart-kind.sh`, `answers-cursor.sh`, `verification-results.sh`, `typed-block-parity.sh`, `architecture-kinds.sh`, `check-states-publish.sh`, `plan-pointer-drive.sh`, `dispatch-session-settings.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh`, `hook-prompt-two-builds.sh`, `dispatch-unreadable-rows.sh`, [`lib/dispatch-live-test.sh`](./dispatch-live-test.md#libdispatch-live-testsh) and `write-counts.sh` source it themselves.

```sh
. "$root/scripts/e2e/lib/run-verdict.sh"     # sourced, never run
cleanup() {
  local status=$?
  …                                          # the teardown
  run_verdict "$status" "<label>: PASS in …" "<label>: FAIL at $check after …"
}
trap cleanup EXIT
…                                            # the checks
run_end                                      # the statement after the last check
```

bash runs the `EXIT` trap of a shell that a signal ends (a closed pane's `HUP`, a Ctrl-C's `INT` or `timeout`'s `TERM`, none of them trapped) with `$?` at the status of the last command it finished, which is often 0.
A trap that reads the status alone then prints PASS for a run that never reached its last check.
So a run passes only when it also reached its end:
the script calls `run_end` as the statement after its last check, nothing else sets the mark, and nothing but the shell's end runs after it.
Past each `fi` of an `if` around it and each `else` branch, which does not run after it, the next line of code is none, the `)` that ends the subshell it runs in, or an `exit 0`.
Or it is the closing brace of a function, and then every call of that function, in the script and in each script that sources it, stands alone on its line and is held to the same rule in its own shell, as `live_daemon_proof` and `busy-relaunch-delivery.sh`'s `negative_control` are.
A run a signal ends never reaches that statement, so the mark alone keeps it from passing.

The lib sets no signal trap, and a script needs none for this rule.
bash runs a trapped signal's handler only once the foreground command returns, and a proof runs its driver in the foreground for up to an hour, so a trap would make a killed proof wait for its driver:
measured in a Legion pod, a `TERM` trap held a shell's exit for 6069 ms behind a 6 s `sleep`, against 1217 ms with no trap.
`answers-cursor.sh`, `verification-results.sh`, `typed-block-parity.sh`, `architecture-kinds.sh`, `check-states-publish.sh`, `plan-pointer-drive.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh`, `dispatch-session-settings.sh` and [`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh) trap `INT` and `TERM` for their own teardown, and pass the signal's status (130, 143) to `run_verdict`:
`dispatch-session-settings.sh` traps each to an `exit` with that status, which its `EXIT` trap reads, and the other nine trap each to their teardown with it.
A `HUP`, which none of them traps, reaches their `EXIT` trap as status 0 and reads FAIL by the mark.
`dispatch-session-settings.sh` starts each process it stops in a process group of its own, so in an issue pod those stops hang up none of its callers ([its section](../dispatch-session-settings.md#dispatch-session-settingssh)).
Its `EXIT` trap ignores `HUP` once it starts, so a second signal does not cut its cleanup or its verdict short.

Unlike those body-level traps, [`lib/hnsw-freeze.sh`](./hnsw-freeze.md#libhnsw-freezesh) installs INT and TERM handlers only after EXIT cleanup begins.
During proof work it leaves both signals untrapped.
During cleanup, it records a signal without skipping either cleanup attempt; an existing proof failure keeps its original status.
The kind proofs that source [`lib/kind-sandbox.sh`](./kind-sandbox.md#libkind-sandboxsh) and set no body-level trap also set an empty trap for INT and TERM as their cleanup's second step, so that bash ignores a second signal and it does not cut their cleanup short.
A second TERM that comes before that step can still end the proof with no cleanup, since bash 5.2 ends a shell at once on a second terminating signal it does not trap while it runs the `EXIT` trap of the first.
Two TERMs sent back to back, as `timeout` sends them, did so in 2 of 150 runs when the first came during a builtin, and in none of 150 during a call of `lib/kind-sandbox.sh`;
[that library's page](./kind-sandbox.md#libkind-sandboxsh) gives the numbers before this change and for a burst.
These proofs accept that loss rather than a body-level trap that would hold a killed proof behind its driver.

Each item below names a function, then what it does.

- `run_end`

  marks the run as having reached its end

- `run_passed STATUS`

  answers 0 when STATUS is 0 and the run reached its end: the one rule the two below read

- `run_status STATUS`

  prints STATUS, or 1 for a status of 0 the run did not reach its end with, for a teardown that keeps evidence for a failure ([`lib/kind-sandbox.sh`](./kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_teardown`, `share-volumes-kind.sh`'s `release_shares`), so a killed run keeps its evidence too

- `run_verdict STATUS PASSED FAILED`

  the `EXIT` trap's last command, or, where the trap still waits for its transcript after the line ([`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh)'s `cleanup`), the last command of a subshell of the trap: prints PASSED on stdout and exits 0 for a run that passed;
  prints `the run stopped before its end, by a signal or an exit of its own: its status 0 is no pass`, then FAILED, on stderr and exits 1 for a status of 0 with no mark;
  prints FAILED on stderr and exits with STATUS otherwise.
  A shell a signal ended keeps that signal's status (129, 130, 143) whatever the trap exits with:
  bash ends it with the signal once the trap returns

The mark is the shell's own variable.
A subshell starts with the value the shell had when it forked, so a run made in a subshell (`lib/live-daemon-proof.sh`'s, inside `approved-version-news.sh` and `busy-relaunch-delivery.sh`'s negative control) sets its own mark, and the script around it calls its own `run_end`.
