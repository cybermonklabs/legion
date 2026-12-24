# Control patches

A live proof's negative control is a patch that mutates one rule of the product in a private copy of the tree.
The driver applies it, builds the copy, runs the mutant and requires the proof's named assertion to fail.
When a patch no longer applies, or its mutant no longer compiles, the driver stops at that control, after every step before it ran.
The nightly run of `.github/workflows/e2e.yaml` runs `issue-create-clients.sh` and `issue-create-receiver.sh` with their controls.
`composed-workflows.sh` runs a control only when a person gives it `--control`.
So without the tests below, a broken control shows only when its driver next runs.

Most control patches have a test in the build graph that applies the patch to a copy of what it mutates and builds the copy, with no run.
A pull request that changes the patch, its driver, or the code the patch applies to runs that test, so the break fails the pull request and names the control.
The test runs in the test legs of `ci.yaml`, which select it from the graph like any other test.

## The tests

- A Go control: `go_control_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl), `control_<driver>_<control>` beside the `go_library` the patch mutates.
  It applies the patch to a copy of the package's sources and embedded files with `patch --batch --forward --fuzz=0 -p1`.
  It takes no fuzz, as neither the drivers' `patch --fuzz=0` nor composed-workflows' `git apply` does, and `--forward`, which no driver passes, refuses a patch the package already holds rather than reversing it.
  A patch that names a file the package does not hold, or that adds or removes a file, fails.
  The copy compiles against the archives of the package's dependencies that the graph already holds, so a run compiles the mutated package alone, not the binary the driver links.

- A Go control that runs a test: `go_control_run_test` links the patched library into the test and any binaries in the test's runfiles.
  It repeats the test's tags, services and environment and uses that test's configured runfiles.
  Give it the exact test or subtest name and a diagnostic from the expected failing assertion.
  A passing test, a different failure, or no matching `=== RUN` line fails the control.
  A script test supplies its arguments and its equivalent run line.

A failure names the control: `control <driver>-<control>: ... does not apply`, or the compiler's error in the build of `control_<driver>_<control>`.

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
| [`sim/controls/run.sh`](../../../packages/daemon/internal/agentsession/sim/doc.go) | `ack-before-commit` | `//packages/daemon/internal/agentsession/gateway:control_simulation_ack_before_commit` |
| | `fence-without-epoch` | `//packages/daemon/internal/agentsession/sessionlog:control_simulation_fence_without_epoch` |
| | `start-without-fenced-write` | `//packages/daemon/internal/agentsession/executor:control_simulation_start_without_fenced_write` |
| | `act-before-saving`, `rerun-in-doubt` | `//packages/daemon/internal/agentsession/driver:control_simulation_*` |
| | `result-after-cancel` | `//packages/daemon/internal/core/agentsession:control_simulation_result_after_cancel` |
| [`packages/daemon/internal/agentsession/e2e/controls.sh`](../../../packages/daemon/internal/agentsession/e2e/controls.sh) | `driver-ignores-record`, `driver-keeps-history`, `driver-reads-whole-log` | `//packages/daemon/internal/agentsession/e2e:control_e2e_driver_*` |
| | `driver-ignores-gone-executors` | `//packages/daemon/internal/agentsession/e2e:control_e2e_driver_ignores_gone_executors` |
| | `executor-ignores-lost-records` | `//packages/daemon/internal/agentsession/e2e:control_e2e_executor_ignores_lost_records` |
| | `authenticate-first-caller`, `log-permits-every-actor` | `//packages/daemon/internal/agentsession/e2e:control_e2e_authenticate_first_caller`, `//packages/daemon/internal/agentsession/e2e:control_e2e_log_permits_every_actor` |
| | `accept-oversized-prompt`, `ignore-route-image-limits`, `ignore-anthropic-many-image-limit` | `//packages/daemon/internal/agentsession/e2e:control_e2e_accept_oversized_prompt`, `//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_route_image_limits`, `//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_anthropic_many_image_limit` |
| | `accept-ineffective-shake`, `stop-at-ineffective-shake` | `//packages/daemon/internal/agentsession/e2e:control_e2e_accept_ineffective_shake` (run by the driver's own test, since the end-to-end binary's shake protects the mock models' whole windows), `//packages/daemon/internal/agentsession/e2e:control_e2e_stop_at_ineffective_shake` |
| | `ignore-summary-size` | `//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_summary_size` |
| | `unbound-summary-transcript` | `//packages/daemon/internal/agentsession/e2e:control_e2e_unbound_summary_transcript` |
| | `ignore-provider-image-budgets` | `//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_provider_image_budgets` |
| | `ignore-tool-tokens` | `//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_tool_tokens` |
| | `fail-when-no-compaction-fits` | `//packages/daemon/internal/agentsession/e2e:control_e2e_fail_when_no_compaction_fits` |
| | `treat-all-images-as-wide` | `//packages/daemon/internal/agentsession/e2e:control_e2e_treat_all_images_as_wide` |
| | `ignore-summary-output-tokens` | `//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_summary_output_tokens` |
| | `ignore-fallback-image-tokens` | `//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_fallback_image_tokens` |
| | `measure-tail-by-index` | `//packages/daemon/internal/agentsession/e2e:control_e2e_measure_tail_by_index` |
| | `shallow-step-prefix` | `//packages/daemon/internal/agentsession/e2e:control_e2e_shallow_step_prefix` |

`//scripts:e2e_control_patches` inventories the harness's A18 patches, and `//scripts:simulation_control_patches` inventories the simulator patches.

Six patches under those directories have no control test: `settings-drops` and `signin-scopes` of `issue-create-clients.sh` and `send-order-case1` and `send-order-case3` of `live-conversation.ts`, which their drivers apply when they run; `hook-prompt-two-builds-legacy.patch`, which applies only to the archived base tree; and `daemon-go-job-planted.patch`, which only adds two test files, so only a new file of one of those names stops it applying, and `go_control_test` refuses a patch that adds files.
