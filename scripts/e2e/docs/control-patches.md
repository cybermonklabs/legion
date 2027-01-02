# Control patches

A live proof's negative control is a patch that mutates one rule of the product in a private copy of the tree.
The driver applies it, builds the copy, runs the mutant and requires the proof's named assertion to fail.
When a patch no longer applies, or its mutant no longer compiles, the driver stops at that control, after every step before it ran.
`composed-workflows.sh` runs a control only when a person gives it `--control`.
So without the tests below, a broken control shows only when its driver next runs.

A patch that changes the schema or stored rows appends one migration to the set that `migration_set.go` loads, with a version later than every real one.
It edits no migration file and no baseline, so a new baseline needs no change of the patch.
It adds no file either, because the tests below refuse a patch that adds or removes one.

Some control patches have a test in the build graph that applies the patch to a copy of what it mutates and builds the copy, with no run.
A pull request that changes the patch, its driver, or the code the patch applies to runs that test, so the break fails the pull request and names the control.
The test runs in the `ci` job of `ci.yaml`, which selects it from the graph like any other test.

## The tests

- A Go control: `go_control_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl), `control_<driver>_<control>` beside the `go_library` the patch mutates.
  Use `additional_libraries` when the patch mutates more than one library, as `resend-mcp-call-executor` does.
  The rule applies the patch once to the libraries' sources and embedded files with `patch --batch --forward --fuzz=0 --no-backup-if-mismatch -p1`.
  `--fuzz=0` requires the patch context to match; `--forward` refuses a patch the sources already hold rather than reversing it.
  A patch that names a file outside those libraries, or that adds or removes a file, fails.
  Each copy compiles against its existing dependency archives.
  This check does not link the binary the driver runs.

A failure names the control: `control <driver>-<control>: ... does not apply`, or the compiler's error in the build of `control_<driver>_<control>`.

## Run tests

A `go_control_run_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl) links patched sources into a test and its data binaries.
It passes only if the named test runs, fails, and prints every expected diagnostic.
The target must mirror the clean test's services, environment, and placement.

`//scripts:e2e_control_runs` requires a runtime target for each single-library harness patch under `packages/daemon/internal/agentsession/e2e/controls/`.
Its planted control verifies that an unregistered patch is refused.
`//scripts:e2e_paired_control_patches` covers the two executor-resend patches at compile time.
Run them together with `bash packages/daemon/internal/agentsession/e2e/controls.sh driver-resends-mcp-executor`: the driver must attempt the resend and the executor must accept it before the real server can receive two requests.
`//scripts:e2e_control_patches` checks the sendable-input controls; `//scripts:simulation_control_patches` checks the simulator controls.
These inventories count patches actually applied by the named targets, not patches merely included as data.
`//scripts:simulation_control_runs` requires a run target for each single-library simulator patch under `packages/daemon/internal/agentsession/sim/controls/`.
`resend-mcp-call-executor` mutates both the driver and the executor, so `sim:paired_control_patches` holds it outside that inventory: its compile test covers both libraries, and `sim/controls/run.sh resend-mcp-call-executor` runs it.

A control of a data file compiles nothing again.
Any other control compiles and links again its test, and each Go command that the test's `data` holds, also a command that the patch does not touch.
Where the patched library is a test, or a command in `cmd/<name>`, every other package of this repository is the one that a build without the control makes, since nothing imports a test or a command.
For any other library, the control compiles again every package of this repository that the test builds.
Third-party packages, the standard library and the build's own Go tools are the ones that a build without the control makes.
`_MAIN_IMPORTPATHS` in [`rules_go-control-patch-config.patch`](../../../bazel/patches/rules_go-control-patch-config.patch) tells this repository's packages from third-party ones by import path, so a new Go module with another prefix needs a line there.
Without it, the module's packages build without this repository's build tags.
A control that reaches its library through that module fails: with `the test passed against the mutant`, with `package conflict error` at the link, or in rules_go's analysis.

## The controls with a test

| Driver | Controls | Tests |
| --- | --- | --- |
| [`issue-create-clients.sh`](issue-create-clients.md#controls) | `old-constraint` | `//packages/envoy/internal/dispatch/store:control_issue_create_clients_old_constraint` |
| [`issue-create-receiver.sh`](issue-create-receiver.md) | `backfill` | `//packages/envoy/internal/dispatch/store:control_issue_create_receiver_backfill` |
| | `pod-name` | `//packages/envoy/internal/cipher/identity/kubernetes:control_issue_create_receiver_pod_name` |
| | `unknown-off` | `//packages/envoy/cmd/dispatch:control_issue_create_receiver_unknown_off` |
| [`issue-create-scope.sh`](issue-create-scope.md#controls) | `fixed-session` | `//packages/envoy/internal/cipher/identity/kubernetes:control_issue_create_scope_fixed_session` |
| | `pod-name` | The receiver's `pod-name` target above |
| [`composed-workflows.sh`](composed-workflows.md) | `drop-client-issue` | `//packages/daemon/internal/dispatch:control_composed_workflows_drop_client_issue` |
| | `remove-issue` | `//packages/envoy/internal/dispatch/pmdoc:control_composed_workflows_remove_issue` |
| | `accept-dependency-cycle`, `access-bypass`, `drop-removal-notice`, `management-fence`, `parent-approval` | `//packages/envoy/internal/dispatch/api:control_composed_workflows_*` |
| | `live-manager` | `//packages/envoy/internal/dispatch/workflowstore:control_composed_workflows_live_manager` |
| [`sim/controls/run.sh`](../../../packages/daemon/internal/agentsession/sim/doc.go) | `ack-before-commit` | `//packages/daemon/internal/agentsession/gateway:control_simulation_ack_before_commit` |
| | `fence-without-epoch` | `//packages/daemon/internal/agentsession/sessionlog:control_simulation_fence_without_epoch` |
| | `executor-sends-before-start`, `start-without-fenced-write` | `//packages/daemon/internal/agentsession/executor:control_simulation_*` |
| | `act-before-saving`, `driver-sends-before-start`, `resend-mcp-call`, `resend-mcp-call-executor`, `rerun-in-doubt` | `//packages/daemon/internal/agentsession/driver:control_simulation_*` |
| | `result-after-cancel` | `//packages/daemon/internal/core/agentsession:control_simulation_result_after_cancel` |
| [`harness controls.sh`](../../../packages/daemon/internal/agentsession/e2e/controls.sh) | Single-library harness controls | `//scripts:e2e_control_runs` lists their runtime targets |
| | Executor resend pair | `//scripts:e2e_paired_control_patches` lists both compile targets; run the pair with `controls.sh driver-resends-mcp-executor` |

## The controls without a test

Only their drivers apply these patches when they run:

| Driver | Controls without a control test |
| --- | --- |
| `issue-create-clients.sh` | `edit-drops`, `mint-authority`, `p0`, `read-beside`, `read-only`, `settings-drops`, `signin-scopes` |
| `issue-create-receiver.sh` | `no-person`, `other-project`, `owner`, `v1-only` |
| `issue-create-scope.sh` | The receiver's `other-project` and `v1-only`, and `no-refusal`, `skip-v1` |
| [`disk-sizes.sh`](disk-sizes.md) | `no-path-limit` |
| `live-conversation.ts` | `send-order-case1`, `send-order-case3` |
| `hook-prompt-two-builds.sh` | `hook-prompt-two-builds-legacy.patch`, which applies only to the archived base tree |
