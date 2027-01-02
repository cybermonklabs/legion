# Control patches

A live proof's negative control is a patch that mutates one rule of the product in a private copy of the tree.
The driver applies it, builds the copy, runs the mutant and requires the proof's named assertion to fail.
When a patch no longer applies, or its mutant no longer compiles, the driver stops at that control, after every step before it ran.
`composed-workflows.sh` runs a control only when a person gives it `--control`.
So without the tests below, a broken control shows only when its driver next runs.

Most control patches have a test in the build graph that applies the patch to a copy of what it mutates and builds the copy, with no run.
A pull request that changes the patch, its driver, or the code the patch applies to runs that test, so the break fails the pull request and names the control.
The test runs in the test legs of `ci.yaml`, which select it from the graph like any other test.

## The tests

- A Go control: `go_control_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl), `control_<driver>_<control>` beside the `go_library` the patch mutates.
  Use `additional_libraries` when the patch mutates more than one library, as `resend-mcp-call-executor` does.
  The rule applies the patch once to the libraries' sources and embedded files with `patch --batch --forward --fuzz=0 --no-backup-if-mismatch -p1`.
  `--fuzz=0` requires the patch context to match; `--forward` refuses a patch the sources already hold rather than reversing it.
  A patch that names a file outside those libraries, or that adds or removes a file, fails.
  Each copy compiles against its existing dependency archives. This check does not link the binary the driver runs.

A failure names the control: `control <driver>-<control>: ... does not apply`, or the compiler's error in the build of `control_<driver>_<control>`.

## Run tests

A `go_control_run_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl) links patched libraries or test sources (`control_sources = True`) into a test and its data binaries. It passes only if the named test runs, fails, and prints every expected diagnostic. Analysis rejects differences in services, environment or placement. `outer_deadline` can bound the filtered run, including service setup and cleanup, without changing the source test's deadline.
`//scripts:e2e_control_runs` requires a runtime target for each single-library harness patch under `packages/daemon/internal/agentsession/e2e/controls/`. Its planted control verifies that an unregistered patch is refused.
`//scripts:e2e_paired_control_patches` covers the two executor-resend patches at compile time. Run them together with `bash packages/daemon/internal/agentsession/e2e/controls.sh driver-resends-mcp-executor`: the driver must attempt the resend and the executor must accept it before the real server can receive two requests.
`//scripts:e2e_control_patches` checks the sendable-input controls; `//scripts:simulation_control_patches` checks the simulator controls. These inventories count patches actually applied by the named targets, not patches merely included as data.

## The controls with a test

| Driver | Controls | Tests |
| --- | --- | --- |
| [`issue-create-clients.sh`](issue-create-clients.md#controls) | `edit-drops`, `mint-authority`, `p0`, `read-beside`, `read-only` | `//packages/envoy/internal/dispatch/api:control_issue_create_clients_*` |
| | `old-constraint` | `//packages/envoy/internal/dispatch/store:control_issue_create_clients_old_constraint` |
| [`issue-create-receiver.sh`](issue-create-receiver.md) | `no-person`, `other-project`, `owner`, `v1-only` | `//packages/envoy/internal/dispatch/api:control_issue_create_receiver_*` |
| | `backfill` | `//packages/envoy/internal/dispatch/store:control_issue_create_receiver_backfill` |
| | `pod-name` | `//packages/envoy/internal/cipher/identity/kubernetes:control_issue_create_receiver_pod_name` |
| | `unknown-off` | `//packages/envoy/cmd/dispatch:control_issue_create_receiver_unknown_off` |
| [`issue-create-scope.sh`](issue-create-scope.md#controls) | `no-refusal`, `skip-v1` | `//packages/envoy/internal/dispatch/api:control_issue_create_scope_*` |
| | `fixed-session` | `//packages/envoy/internal/cipher/identity/kubernetes:control_issue_create_scope_fixed_session` |
| | `v1-only`, `other-project`, `pod-name` | The receiver targets above |
| [`composed-workflows.sh`](composed-workflows.md) | `drop-client-issue` | `//packages/daemon/internal/dispatch:control_composed_workflows_drop_client_issue` |
| | `remove-issue` | `//packages/envoy/internal/dispatch/pmdoc:control_composed_workflows_remove_issue` |
| | `v87-drop-owner-hint` | `//packages/daemon/internal/prompts:control_composed_workflows_v87_drop_owner_hint` |
| [`sim/controls/run.sh`](../../../packages/daemon/internal/agentsession/sim/doc.go) | `ack-before-commit` | `//packages/daemon/internal/agentsession/gateway:control_simulation_ack_before_commit` |
| | `fence-without-epoch` | `//packages/daemon/internal/agentsession/sessionlog:control_simulation_fence_without_epoch` |
| | `executor-sends-before-start`, `start-without-fenced-write` | `//packages/daemon/internal/agentsession/executor:control_simulation_*` |
| | `act-before-saving`, `driver-sends-before-start`, `resend-mcp-call`, `resend-mcp-call-executor`, `rerun-in-doubt` | `//packages/daemon/internal/agentsession/driver:control_simulation_*` |
| | `result-after-cancel` | `//packages/daemon/internal/core/agentsession:control_simulation_result_after_cancel` |
| [`harness controls.sh`](../../../packages/daemon/internal/agentsession/e2e/controls.sh) | Single-library harness controls | `//scripts:e2e_control_runs` lists their runtime targets |
| | Executor resend pair | `//scripts:e2e_paired_control_patches` lists both compile targets; run the pair with `controls.sh driver-resends-mcp-executor` |
| | `fork-uses-latest-definition` | `//packages/daemon/internal/agentsession/e2e:control_e2e_fork_uses_latest_definition_run` |
| | `fork-drops-inherited-hooks` | `//packages/daemon/internal/agentsession/e2e:control_e2e_fork_drops_inherited_hooks_run` |
| | `driver-drops-bundle-hooks` | `//packages/daemon/internal/agentsession/e2e:control_e2e_driver_drops_bundle_hooks_run` |
| | `fork-restores-rewind-target-definition` | `//packages/daemon/internal/agentsession/e2e:control_e2e_fork_restores_rewind_target_definition_run` |
| | `driver-runs-bundle-hook-twice` | `//packages/daemon/internal/agentsession/e2e:control_e2e_driver_runs_bundle_hook_twice_run` |
| | `driver-cost-grows-with-history` | `//packages/daemon/internal/agentsession/e2e:control_e2e_driver_cost_grows_with_history_run` and `//packages/daemon/internal/agentsession/e2e:control_e2e_driver_cost_grows_with_history_split_run` |

`settings-drops` and `signin-scopes` of `issue-create-clients.sh` and `send-order-case1` and `send-order-case3` of `live-conversation.ts` are applied by their proof drivers. `hook-prompt-two-builds-legacy.patch` applies only to the archived base tree. `daemon-go-job-planted.patch` adds two test files, which `go_control_test` does not support.

## Fork and rewind simulation controls

[`sim/controls/run.sh`](../../../packages/daemon/internal/agentsession/sim/controls/run.sh) runs each mutant against its simulation witness. `//scripts:simulation_control_patches` checks that each simulation patch has a Bazel control test that applies it.

| Control | Bazel test |
| --- | --- |
| `fork-cover-request-only` | `//packages/daemon/internal/agentsession/driver:control_simulation_fork_cover_request_only` |
| `fork-skip-recovered-close` | `//packages/daemon/internal/agentsession/driver:control_simulation_fork_skip_recovered_close` |
| `fork-reads-head` | `//packages/daemon/internal/agentsession/gateway:control_simulation_fork_reads_head` |
| `fork-clear-unlisted-input` | `//packages/daemon/internal/agentsession/sessionlog:control_simulation_fork_clear_unlisted_input` |
| `fork-rewrite-after-crash` | `//packages/daemon/internal/agentsession/sessionlog:control_simulation_fork_rewrite_after_crash` |
| `fork-start-during-rewind` | `//packages/daemon/internal/agentsession/sessionlog:control_simulation_fork_start_during_rewind` |
| `fork-rewind-before-turn-ends` | `//packages/daemon/internal/core/agentsession:control_simulation_fork_rewind_before_turn_ends` |
