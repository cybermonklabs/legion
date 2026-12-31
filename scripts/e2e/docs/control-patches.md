# Control patches

A live proof's negative control is a patch that mutates one rule of the product in a private copy of the tree.
The driver applies it, builds the copy, runs the mutant and requires the proof's named assertion to fail.
When a patch no longer applies, or its mutant no longer compiles, the driver stops at that control, after every step before it ran.
`composed-workflows.sh` runs a control only when a person gives it `--control`.
So without the tests below, a broken control shows only when its driver next runs.

A patch that edits a migration gives the file a `-- replaces:` line that names its text on `main`.
A baseline names the text of each migration that it covers, and the store refuses a covered file whose text the baseline does not name.
With the line, the store accepts the edited file under every baseline, so a new baseline needs no change of the patch.

Some control patches have a test in the build graph that applies the patch to a copy of what it mutates and builds the copy, with no run.
A pull request that changes the patch, its driver, or the code the patch applies to runs that test, so the break fails the pull request and names the control.
The test runs in the `ci` job of `ci.yaml`, which selects it from the graph like any other test.

## The tests

- A Go control: `go_control_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl), `control_<driver>_<control>` beside the `go_library` the patch mutates.
  It applies the patch to a copy of the package's sources and embedded files with `patch --batch --forward --fuzz=0 -p1`.
  It takes no fuzz, as neither the drivers' `patch --fuzz=0` nor composed-workflows' `git apply` does, and `--forward`, which no driver passes, refuses a patch the package already holds rather than reversing it.
  A patch that names a file the package does not hold, or that adds or removes a file, fails.
  The copy compiles against the archives of the package's dependencies that the graph already holds, so a run compiles the mutated package alone, not the binary the driver links.

A failure names the control: `control <driver>-<control>: ... does not apply`, or the compiler's error in the build of `control_<driver>_<control>`.

## Run tests

A `go_control_run_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl) goes further: it links the patched library, or the patched sources of a `go_test` it names as its library (one that sets `control_sources = True`), into a test and that test's data binaries, runs the test, and passes only when the run fails and prints each of the control's message lines.
Analysis refuses one whose tags, services or env differ from the test it runs; the end-to-end run tests also take their test's size and deadline (`E2E_SIZE`, `E2E_DEADLINE`).
`//scripts:e2e_control_runs` holds every patch under `packages/daemon/internal/agentsession/e2e/controls/` to such a test: it fails for a patch with only an apply or compile test, and it fails unless it refuses a planted patch that no test runs.
`//scripts:entry16_judge_control_runs` and `//scripts:entry16_serving_control_runs` hold the broker judge's control patches under `packages/envoy/cmd/cipherd/controls/` to such tests the same way.
Those controls and both checks are manual, so CI runs none of them; the tests they run also run unmutated in `//packages/envoy/cmd/cipherd`'s standing test targets.
The startup-aggregate controls' message matches a failure whatever caused it, so read the run's output to tell the mutant's aggregate end from the end of the test's parent.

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

## The controls without a test

Only their drivers apply these patches when they run:

| Driver | Controls without a control test |
| --- | --- |
| `issue-create-clients.sh` | `edit-drops`, `mint-authority`, `p0`, `read-beside`, `read-only`, `settings-drops`, `signin-scopes` |
| `issue-create-receiver.sh` | `no-person`, `other-project`, `owner`, `v1-only` |
| `issue-create-scope.sh` | The receiver's `other-project` and `v1-only`, and `no-refusal`, `skip-v1` |
| `live-conversation.ts` | `send-order-case1`, `send-order-case3` |
| `hook-prompt-two-builds.sh` | `hook-prompt-two-builds-legacy.patch`, which applies only to the archived base tree |
