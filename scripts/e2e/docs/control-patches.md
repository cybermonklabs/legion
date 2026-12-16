# Control patches

A live proof's negative control is a patch that mutates one rule of the product in a private copy of the tree.
The driver applies it, builds the copy, runs the mutant and requires the proof's named assertion to fail.
When a patch no longer applies, or its mutant no longer compiles, the driver stops at that control, after every step before it ran.
Only the nightly run of `.github/workflows/e2e.yaml` runs the drivers, so such a break used to show first there.

Each control patch has a test in the build graph that applies the patch to a copy of what it mutates and builds the copy, with no run.
A pull request that changes the patch, its driver, or the code the patch applies to runs that test, so the break fails the pull request and names the control.
The test runs in the test legs of `ci.yaml`, which select it from the graph like any other test.

## The tests

- A Go control: `go_control_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl), `control_<driver>_<control>` beside the `go_library` the patch mutates.
  It applies the patch to a copy of the package's sources and embedded files with `patch --batch --forward --fuzz=0 -p1`, as the drivers apply their controls, and with no reversal of a patch the package already holds.
  A patch that names a file the package does not hold, or that adds or removes a file, fails.
  The copy compiles against the archives of the package's dependencies that the graph already holds, so a run compiles the mutated package alone, not the binary the driver links.

- A TypeScript control: a `bun_script_test` in `scripts/BUILD.bazel` that applies the patch in its copy of the tree, then runs the type checks the driver runs.
  It runs neither the dashboard's bundle build nor contracts' `gen:go`.

A failure names the control: `control <driver>-<control>: ... does not apply`, or the compiler's error in the build of `control_<driver>_<control>`.

## The inventory

`//scripts:e2e_control_patches` holds every patch under `scripts/e2e/testdata/` and `scripts/e2e/controls/` to one control test, or to a reason in its `excluded` that it has none.
A new control patch fails it until a control test applies it, so a new control cannot skip the check.

| Driver | Controls | Tests |
| --- | --- | --- |
| [`issue-create-clients.sh`](issue-create-clients.md#controls) | `edit-drops`, `mint-authority`, `p0`, `read-beside`, `read-only` | `//packages/envoy/internal/dispatch/api:control_issue_create_clients_*` |
| | `old-constraint` | `//packages/envoy/internal/dispatch/store:control_issue_create_clients_old_constraint` |
| | `settings-drops`, `signin-scopes` | `//scripts:control_issue_create_clients_*` |
| [`issue-create-receiver.sh`](issue-create-receiver.md) | `no-person`, `owner`, `v1-only` | `//packages/envoy/internal/dispatch/api:control_issue_create_receiver_*` |
| | `backfill` | `//packages/envoy/internal/dispatch/store:control_issue_create_receiver_backfill` |
| | `unknown-off` | `//packages/envoy/cmd/dispatch:control_issue_create_receiver_unknown_off` |
| [`controller-exchange.sh`](controller-exchange.md) | `all-pods`, `controller-shared` | `//packages/daemon/internal/runtime/sandbox:control_controller_exchange_*` |
| | `daemon-broker` | `//packages/daemon/internal/daemon:control_controller_exchange_daemon_broker` |
| | `no-account-accepted` | `//packages/daemon/internal/config:control_controller_exchange_no_account_accepted` |
| [`composed-workflows.sh`](composed-workflows.md) | `drop-client-issue` | `//packages/daemon/internal/dispatch:control_composed_workflows_drop_client_issue` |
| | `remove-issue` | `//packages/envoy/internal/dispatch/pmdoc:control_composed_workflows_remove_issue` |

Two patches under those directories have no control test, each for the reason `excluded` gives: `hook-prompt-two-builds-legacy.patch` applies to the archived base tree, and `daemon-go-job-planted.patch` adds two test files and changes no file of this tree.
