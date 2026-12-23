# lib/live-daemon-proof.sh

The run a whole-daemon live proof makes around its driver.
Every entry script that sources this file differs from the others only in what its driver proves, so each sets its own values and makes this run.
[`approved-version-news.sh`](../approved-version-news.md#approved-version-newssh) makes it twice, once for each of its parts, each in a subshell rather than as its last command, since it reads each run's outcome and the driver's output to count the checks and the runs and to judge its negative control.
`busy-relaunch-delivery.sh --base-commit <rev>` makes it once over a `git archive` of that commit instead, in a subshell whose `root` is that tree, so the run's exit trap is the subshell's and the script goes on to read the run's `proof.log`.
`left-session-claims.sh --base-commit <rev>` and `production-check-look-id.sh --base-commit <rev>` make it the same way.
[`tasks.sh`](../tasks.md#taskssh) makes it once, in a subshell as its last command, so the script's own exit trap puts back the source edit that a control made.
[`composed-workflows.sh`](../composed-workflows.md#composed-workflowssh) makes it once in a subshell rather than as its last command, under the label `composed workflows` or, for a pinned writer capture, `composed workflow writer capture`, since it then reads each named case's or form's line in the driver's output and its completion record.
[`lib/live-rig.sh`](./live-rig.md#liblive-rigsh) sources this file too, and makes a run of its own rather than this one: it takes this file's `begin`, `note`, `pass`, `refuse` and `fail`, `build_daemon_driver` and `require_test_pg_dsn` (below), and the helpers this file sources (`transcript_to`, `run_verdict`, `run_end`, `go_tests_passed`, and `lib/nats-server.sh`'s `require_nats_server`, below).

```sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"     # sourced, never run
live_daemon_proof LABEL SLUG TEST EVIDENCE [TIMEOUT [DRIVER [STAMP]]]    # the script's last command, or a subshell's, as above
```

An entry script whose driver runs this checkout's `dispatch` CLI (`handoff-records.sh`, `review-head-relaunch.sh`, `left-session-claims.sh`, `step-records.sh`, `plan-ratings.sh`, `tasks.sh`, `plan-roles.sh`), or the plugin's code under bun out of this checkout (`issue-branch-after-merge.sh`), calls `require_dispatch_cli` between the two lines above: it refuses a host with no `bun` on PATH or no `node_modules` at the checkout's root with `FAIL prerequisites: …` and exit 1, before the run builds or starts anything, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from and runs the CLI out of.
`left-session-claims.sh --base-commit <rev>` calls it inside the subshell of its base run, once `root` names the base tree, so the base run builds Dispatch and the listener from that tree and runs its CLI.

`check_jj` fails the run with `FAIL <check>: …` and exit 1 unless the jj the daemon runs, `LEGION_JJ_PATH` where it is set and the `jj` on `PATH` otherwise, is 0.38 or later, read from `jj --version` as the daemon's boot reads it.
[`approved-version-news.sh`](../approved-version-news.md#approved-version-newssh) calls it in its `arguments` check, since each of its runs boots the whole daemon, whose boot refuses an older jj; [`check-states.sh`](../check-states.md#check-statessh) calls it before its run, for the same reason.
[`issue-branch-after-merge.sh`](../issue-branch-after-merge.md#issue-branch-after-mergesh) calls it before `live_daemon_proof`, since its driver's workspaces are jj's too.

`key_leaks KEY_FILE EVIDENCE` prints how many times the key in the file `KEY_FILE` occurs in the evidence directory `EVIDENCE`, and nothing of the key: `grep` reads what it looks for from a pipe, and only the count of matches leaves it.
It looks for the key's first 8 characters, or, where the key is a JWT (three base64url parts joined by dots), for its header, the part before its first dot, since a JWT's first 8 characters are those of every JWT whose header names its algorithm first.
It turns the shell's xtrace off for itself (`local -`) before it reads the file, so a run under `bash -x` traces no part of the key, and it fails, printing no count, where the key file cannot be read or holds nothing.
[`approved-version-news.sh`](../approved-version-news.md#approved-version-newssh) calls it in its `key-leak` check, for a key file's key alone.

`build_daemon_driver OUT [STAMP]` builds a proof's driver, the daemon package's `-tags e2e` test binary, from `root`'s `packages/daemon` into `OUT` (`go test -c -tags e2e ./internal/daemon`).
With a `STAMP`, the merge order `scripts/daemon-contract-order.sh --stamp` prints, it adds `-ldflags "-X github.com/sjawhar/legion/daemon/internal/api.contractOrder=<STAMP>"`; with none, or an empty one, it adds no flag and the binary numbers its entries by id.
The `driver` check builds with it, and so may a caller that builds the driver before the run and hands it over as `DRIVER`; a caller may hand over another build of the package's test binary that holds its `TEST` instead, and that build's flags are the caller's to state.

`require_test_pg_dsn` and `require_nats_server` are the two parts of `prerequisites` that [`lib/live-rig.sh`](./live-rig.md#liblive-rigsh)'s run makes too, so both runs make them in the same words.
Each caller hands `require_test_pg_dsn` its own list of the tools that must be on PATH, `python3` among them, since the loopback guard runs it.
`require_test_pg_dsn TOOL...` refuses, through `refuse` (exit 2), a `LEGION_TEST_PG_DSN` that is unset, fails, through `fail` (exit 1), for each `TOOL` that is not on PATH, and then, once it has unset `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`, refuses one whose host is not loopback (`require_loopback_env`), in the order each run made those checks before.
`require_nats_server` is in `lib/nats-server.sh`, which this file sources, and which [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) sources for it too; it reads the caller's `work`, `nats_envoy` (this file sets it to its own checkout's `packages/envoy`) and `nats_version`, and the caller's `note` and `fail`.
It sets the caller's `nats_bin` to `LEGION_E2E_NATS_BIN`, or, when that names none, to the nats-server `packages/envoy` of the checkout the file was sourced from links, even where a caller later sets `root` to a base tree, built into the run's own `$work/bin` in that module from its go.mod and go.sum (`lib/nats-server.sh`'s `build_nats_server`).
That module must require `nats_version`, v2.15.4 unless the caller sets another, and where its go.mod replaces nats-server, the build links the module version the replace names: the nats-server fork's release.
It fails, through `fail` (exit 1), when it can put none in place or `nats_bin` names no executable, and notes the server's `--version`.

A Bazel target ([`lib/proofs.bzl`](./proofs.md#libproofsbzl)) hands the run what it would otherwise build: `LEGION_E2E_DRIVER` names the driver and stands for `DRIVER` where the caller gives none, `LEGION_E2E_NATS_BIN` the `nats-server`, and `LEGION_E2E_LOOPBACKHOST` the loopbackhost that `claim_nats_host` runs.
Each may be a runfiles path, which `runfile` reads under `TEST_SRCDIR`.
A run handed all three builds no Go program, so `prerequisites` needs no `go`; `parent-waits.sh` takes the handed driver for all nineteen of its runs.

The caller sets `set -euo pipefail` and `root`, the checkout.
`live_daemon_proof` starts the transcript ([`lib/transcript.sh`](./transcript.md#libtranscriptsh)) in the evidence directory, then runs the four checks each script's section lists
— `prerequisites`, `broker`, `driver` and `proof` — each printing `== <check>`, what it observed and `ok <check> (<s>s)`, and the first that fails `FAIL <check>: <why>`.
That failure ends the run with exit 2 when it refuses an input of the caller's, and with exit 1 otherwise.
`prerequisites` refuses two inputs: a `LEGION_TEST_PG_DSN` that is unset, and one whose host is not `127.0.0.1`, `localhost` or `::1`, which [`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads before the driver is built and before the broker starts.
It also unsets `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` before that call, so nothing the run starts reads one.
Exit 2 covers one fault of the host as well: [`lib/loopback-dsn.py`](./loopback-dsn.md#libloopback-dsnpy) refuses every DSN where the machine has no libpq, and this file answers that refusal as it answers the other two.
The refusal line tells that case apart, and names libpq and the package to install.
That guard reads the caller's DSN in the shell, and it reaches no further.
The `driver` check then builds the test binary (`build_daemon_driver`, with `STAMP` when the caller gives one), or notes the one `DRIVER` names and builds nothing.
That binary reads every DSN it builds from `LEGION_TEST_PG_DSN` back with pgx before anything connects or creates, which is the second of the two frames that hold the run to the server its caller named.
`DatabaseURL` in `packages/daemon/internal/testpg/testdb/testdb.go` is where that frame is written, and the comment above `require_loopback_dsn` in [`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh) is where this one is.
The `broker` check starts the `nats-server` on a loopback address the run claims ([`packages/envoy/scripts/lib/nats-host.sh`](../../../../packages/envoy/scripts/lib/nats-host.sh), 127.0.0.1 off Linux) and hands the driver `LEGION_E2E_NATS_URL` on that address; this file sources that helper while `root` is still this checkout, so a base tree from before it still runs.
On any exit it stops the `nats-server`, releases that address, removes the work directory and prints its last line through [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh).
That line is `LABEL e2e: PASS in <n>s (evidence: <dir>)` only when `live_daemon_proof` reached its own last statement, `run_end`, and the shell exits 0.
Every other exit prints `LABEL e2e: FAIL at <check> after <n>s (evidence: <dir>)` on stderr.
A run that ended before its last check with status 0 says so on the line before, and exits 1, or with the signal's status when a signal (TERM, INT or HUP) ended it: bash runs the exit trap with status 0 then, so the status alone would read such a run as a pass.
After the PASS or FAIL line, the run's last, a run that exits on its own waits until the transcript's `tee` has written that line and every line before it ([`lib/transcript.sh`](./transcript.md#libtranscriptsh)'s `transcript_close`), and then exits with the status `run_verdict` gave.
So a script that makes the run in a subshell, or in a shell of its own as [`plan-guidance.sh`](../plan-guidance.md#plan-guidancesh) makes its control, prints its own next line after all of the run's.
A run that a signal ended does not wait, so there the script's next line can come before the run's last lines.
The report that bash writes for a job that a signal ended, such as the `Hangup` line that a group HUP leaves for the proof's pipeline, never follows the PASS or FAIL line.
bash writes that report at the end of the wait that reaps the job, and the exit trap's one wait after that line, its wait for the verdict subshell, writes its reports to `/dev/null` while the subshell writes the verdict to the run's stderr.

| argument | is |
| :--- | :--- |
| `LABEL` | the run's name, which its last line prints, for example `child adoption`, `check states`, or `busy relaunch delivery at <sha12>` for a negative control's base run |
| `SLUG` | the name of the run's own files under `TMPDIR` (or `/tmp` when it is unset): the work directory `legion-e2e-SLUG.<pid>.*`, which holds the broker's store and, where the `driver` check builds one, the driver binary `SLUG.test`, and the evidence directory `legion-e2e-SLUG-evidence.*` when `EVIDENCE` is empty |
| `TEST` | the one test the driver runs (`-test.run '^TEST$'`); `proof` fails unless the driver prints its own `--- PASS: TEST (` line, read by `go_tests_passed` ([`lib/go-tests-passed.sh`](./go-tests-passed.md#libgo-tests-passedsh)), so a driver that skipped, or a pattern that matched nothing, is no pass |
| `EVIDENCE` | the evidence directory selected by the entry script, or empty for a fresh directory. The run keeps and prints that directory, which holds `transcript.log`, `nats.log`, `daemon.log` (via `LEGION_E2E_DAEMON_LOG`) and `proof.log`. |
| `TIMEOUT` | the driver's own deadline (`-test.timeout`), 20 minutes unless the entry script sets another. If the caller sets `driver_timeout_flag`, the driver check uses the deadline the built or supplied binary prints for that flag. The check fails if the binary exits nonzero. `check-states.sh` uses `-states.bound`. |
| `DRIVER` | a test binary built before the run with `build_daemon_driver` or another build that includes `TEST`. The caller specifies its build flags and stamp. The helper reports and uses that binary without rebuilding or removing it, and builds a driver in the work directory if none is supplied. `check-states.sh` supplies the binary named by `CHECK_STATES_DRIVER`, if set. |
| `STAMP` | the merge order the check builds the driver with (`build_daemon_driver OUT STAMP`); not given, or empty, the driver numbers its entries by id; the cross-tree modes of [`late-completion.sh`](../late-completion.md), [`completion-rollback.sh`](../completion-rollback.md), and [`owner-steps-client.sh`](../owner-steps-client.md#owner-steps-clientsh) give one so their driver uses the paired release's merge order; a handed `DRIVER` uses its caller's order |

`plan-roles.sh` uses `plan roles` as its `LABEL` and `PLAN_ROLES_EVIDENCE_DIR` as its `EVIDENCE` variable.

The drivers share their Go harness the same way:
`internal/daemon/live_proof_test.go` (no build tag, so the package's ordinary `go test` builds it too) holds the broker and log variables (`LEGION_E2E_NATS_URL`, `LEGION_E2E_DAEMON_LOG`);
the configuration the daemon boots with (`newLiveProof` reads `LEGION_E2E_NATS_URL`, skips when it is unset, and builds the workflow configuration around it);
the stream the daemon's intake consumes;
the Dispatch board stand-in (`liveDispatch`, in `internal/daemon/dispatch_board_test.go` beside it, which holds each issue's status, parent and labels and 404s an issue it does not hold), which the drivers of `handoff-records.sh`, `review-range.sh`, `late-completion.sh`, `step-records.sh`, `plan-ratings.sh`, `plan-guidance.sh`, `plan-task-size.sh`, `owner-steps.sh`, `owner-steps-client.sh`, `look-names-its-check.sh`, `role-holders-real-sessions.sh`, `tasks.sh`, `task-copies.sh`, `issue-branch-after-merge.sh`, `approved-version-news.sh` and `plan-roles.sh` replace with the real Dispatch server;
the store; the seeding of a tree into the next free admission slots (`admit`);
and the envelope, `processed_events` and notice reads and writes a step makes, the notices read by the issue whose architect they tell (`architectNotices`), and GitHub's merge of a pull request (`publishMergeOf`).
`register-gate-basis.sh`'s driver takes the two variables alone from that file and runs on the person-handover rig of `internal/daemon/person_handover_scratch_dispatch_test.go` instead, which `newPersonHandoverRigOn` points at the script's broker and checkout.
`left-session-claims.sh`'s driver runs on that rig too, beside the Envoy listener `startSessionsListener` starts (in `internal/daemon/approved_version_news_sessions_setup_live_test.go`), and runs the CLI through `handoff-records.sh`'s `liveCLICheckout`, `cliShell` and `dispatchCLI`.
The drivers of one issue on an open pull request (`behind-entry-fence.sh`'s, `conflict-no-takeover.sh`'s, `conflict-merger.sh`'s, `phase-entry-converge.sh`'s and `parent-waits.sh`'s), and `held-merge-close.sh`'s, whose root on an open pull request holds the children its scenarios drive, share more of it (`liveIssueProof`), in `internal/daemon/live_issue_proof_test.go`, which carries `//go:build e2e` because no untagged test calls it: that issue's seed and the daemon's boot over the fake runtime, each role's registered session and the turns a step plays on its connection (`liveSession`, `liveClaimant`), GitHub's stand-in for the pull request at the head last pushed (`liveGitHub`), and the envelopes of a push to the issue's branch, GitHub's synchronize and a push onto the base.
`conflict-no-takeover.sh`'s and `conflict-merger.sh`'s drivers share more again (`conflictLive`), in `internal/daemon/conflict_live_test.go`: the daemon's log kept in memory as it is written, what each role topic of the issue took since a step's baseline, the merge-forward messages the daemon logged, the wait for the outbox to have published every message of the issue, the read of a role's connection that must stay silent, the pull request's record of its conflict and its merge forward, and the base branch's rules GitHub answers for a conflicting head.
`review-range.sh`'s driver embeds `handoff-records.sh`'s rig, in `internal/daemon/handoff_records_live_test.go`: Dispatch started and its project made (`startOnDispatch`), the issues created and seeded (`createIssue`, `seedIssues`), the daemon booted (`boot`), and each claim brought to ready and driven over the worker stream (`handoffClaimant`).
`merge-wait-readable.sh`'s and `review-range.sh`'s drivers publish the review App's review, the implementer's push and GitHub's synchronize through one copy of each envelope (`publishReviewAs`, `publishPushOf`, `publishSynchronizeOf`), and `merge-wait-readable.sh`'s and `conflict-merger.sh`'s publish CI's settlement through one (`publishSettlementOf`), in `internal/daemon/github_envelopes_live_test.go`, which carries `//go:build e2e` because no untagged test calls it.
