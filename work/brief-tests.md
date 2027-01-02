# The tests of Envoy's listener after the cut

## Where you work
- Your own git worktree: `/legion/scratch/tmp/i8593/wt-tests`, branch `work/listener-tests` (local only). The Go module is `packages/envoy`.
- Writable: `packages/envoy/cmd/listener/*_test.go`, `packages/envoy/cmd/listener/testdata/`, `packages/envoy/cmd/listener/faults/`, `packages/envoy/cmd/listener/test_groups.bzl`, `packages/envoy/cmd/listener/BUILD.bazel`, `packages/envoy/cmd/listener/listener_variant.bzl`. Nothing else. If a production file looks wrong, stop on that point and report it with `file:line`; do not repair it.
- Commit nothing, push nothing, write nothing to GitHub or Dispatch. Never run `git config`.
- Read first: the root `AGENTS.md`, `packages/envoy/AGENTS.md`, and the guides that they name for Go tests and for `cmd/listener`.

## What happened
Agents no longer get their messages through the listener, so the production code of `packages/envoy/cmd/listener` was cut from about 63,000 to about 6,900 lines (commit `10a1475fe8`). What stays: the webhook routes of the providers, the intake from the queue, the CI summary loop and the CI repairs, the merge-state loop, `GET /v1/github/checks/wait`, the three PUT routes under `/v1/legion/`, the sign-in, health and metrics, and the start steps. What went: registrations, sessions, roles, messages, publish and registry routes, relays, durables of sessions, the edge (`ENVOY_EDGE_PROJECTS`), moves, the leader lease. New files: `main.go`, `stop.go`, `self_health.go`, `old_programs.go`, `answers.go`, `follows.go` (a placeholder, test nothing of it).
The test files that only dealt with what went are deleted. The package's tests do not compile now.

Look at the old tests with `git show c0cc49b4c3:packages/envoy/cmd/listener/<file>`. A full copy of the old package is in `/legion/scratch/tmp/i8593/work/old-listener/` (read only). `/legion/scratch/tmp/i8593/work/tests-all.txt` names for every lost test what it misses. `/legion/scratch/tmp/i8593/work/surv_tests.txt` lists the lost tests that call a function which stays.

## What to do, in this order
1. **Make the package's tests compile and pass.** `go test -tags testhooks -gcflags=-e -run '^$' ./cmd/listener` from `packages/envoy` lists the errors: helpers that were cut (`linesIn`, `soleRecord`, `assertRecordFields`, `readyLine`, `inventoryMessageBytes`, `startBudgetAnswer` and so on). Bring back the helpers that a test of staying code needs, from the old files, trimmed to what is used. Delete a remaining test, or a part of one, that is only about code that went.
2. **Bring back the tests that cover code that stays**, adapted to the new code. Take each from the old file. Skip the parts on sessions, roles, relays, durables, the edge and moves.
   - Sign-in: `apiauth`, `apiauth_broker_required`, `apiauth_credentials`, `apiauth_process`, `body_limit`, `issuer_health`, `spent_proof_given_up`, `start_broker_reconnect`, `edge_forwarded` (the trusted-proxy tests; rename the file, since the edge is gone); in `brokerauth_rig` the registry tests (`TestADaemonsBrokerToken…`, `TestNoBrokerTokenWrites…`, `TestTheLegionKeyPolicy…`, `TestTrustedProxyRegistryWrites…`) and the refusals of narrowed tokens. A delegated token is now refused on every route with 401.
   - `ci_wait` (without the edge's repository tests), `legion_agents` and `legion_agents_unreadable` (the PUT parts, through `newLegionListener`).
   - Health: `healthz_close_ping`, `healthz_hook_stall`, `healthz_incomplete_read`, `healthz_jetstream_stall`, `healthz_readyz`, `healthz_readyz_gate`, `starting_health`, `health_monitor_terminal_recovery`, `self_health_replaced`, `cut_rewatch`, `silent_cut`, and `TestCheckSelfHealth_*`, `TestHealthz…`, `TestMetrics` of `main_test.go`.
   - `missing_buckets_*` (healthz, open, tick order), `merge_state`, `merge_state_move`, `merge_state_readiness_review`, `merge_state_rename`, `intake_lifecycle`, `intake_replay`, `refusal_code` (`TestARouteCheckedTwice…`, `TestAStoreAnswer…`), `webhook_frozen_bus`.
   - Start: `clickhouse_durable`, `start_credential_wait`, `start_late_refusal`, `start_later_connects`, `start_mixed_refusal`, `start_overlap`, `start_replaced_connection`, `start_rule`, `start_server_connection_limit`, `start_store_hooks`, `start_time_gauge`, `startup`, `stream_replicas` (first test), `shutdown_wait` (first test).
   Where an old test used a route that went only to send some request through the sign-in (`/v1/sessions`, `/v1/messages/publish`), use one that stays (`GET /v1/github/checks/wait`, `PUT /v1/legion/projects/{project}` and so on). Where two old tests would now prove the same thing, bring back one.
3. **New tests**, each with a control that fails when the rule is taken out:
   - `old_programs.go`: `POST /v1/interests/subscribe` is answered 409 with the code and the version to install, before the starting gate opens and without a credential; another method or path is passed on; the counter and the log line.
   - `refuseRetiredSettings`: a listener with `ENVOY_EDGE_PROJECTS` or `bus.ListenerRoleEnvVar` set stops at its start and names the setting.
   - The order of the stop in `stop.go`: what a stop waits for, and that a request in flight is still answered.
4. **Clean what the tests' build needs:** `test_groups.bzl` (groups, sizes, shards of tests that are gone), `faults/` (delete each patch whose target file or test is gone; keep and refresh the ones that still bind), `testdata/` (delete what no test reads; write `served-series.txt` again with the test's `-update` flag), `listener_variant.bzl` and the build tag `envoy_observation_test` (delete if nothing uses them). `BUILD.bazel`: remove the rules and targets that only served what went; do not run gazelle, the caller does that.

## How
- The pod's memory is shared by several agents. One Go command at a time, under the lock: `flock /legion/scratch/tmp/i8593/build.lock go test …`. Never `go test ./...`, never a whole-module build, no bazel.
- From `packages/envoy`: `flock /legion/scratch/tmp/i8593/build.lock go test -tags testhooks -count=1 -run '^TestName$' ./cmd/listener/`. Run single tests and small groups; the whole package at most twice, with `-p 1 -parallel 4`.
- CI refuses new tests that are not small, short and one shard, and any raised `shard_count`. A new test takes at most a few seconds. Keep the old groups' names where their tests stay.
- No fixed sleeps: use the package's fake clock and `testwait`.
- Tests prove behaviour. No test that reads source text, asserts a fixed prompt wording, or repeats another one.
- Comments: only what the code cannot show, such as an outside constraint or a reason that a reader might undo. No comment that restates the code, tells the history, names an issue key, or leaves a TODO. Delete such a line where you find it in a file that you change. Test names say the behaviour.
- The repository is public: no names of private infrastructure.
- If your assignment needs CI status, read the assigned head's checks once. Report running checks as running. Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep` around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.
- Do not run `gh`, and do not read or write Dispatch.

## Done when
`flock /legion/scratch/tmp/i8593/build.lock go vet -tags testhooks ./cmd/listener` is clean, the whole package passes once (`go test -tags testhooks -count=1 -p 1 -parallel 4 ./cmd/listener/`), and every item above is done or named with a reason.

## Report
Short: the files you changed by group; each old test of the lists above that you did not bring back, with the reason in a few words; each place where a production file looked wrong, with `file:line` and what you saw; the output of the last whole run; the controls that you tried for the new tests.
