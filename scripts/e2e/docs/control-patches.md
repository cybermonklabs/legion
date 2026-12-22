# Control patches

A live proof's negative control changes one rule or fixture input in a private copy of the tree.
The driver runs that copy and requires the proof's named assertion to fail.
When a patch no longer applies, or its mutant no longer compiles, the driver stops at that control, after every step before it ran.
The nightly run of `.github/workflows/e2e.yaml` runs `issue-create-clients.sh` and `issue-create-receiver.sh` with their controls.
`composed-workflows.sh` runs a control only when a person gives it `--control`.
So without the tests below, a broken control shows only when its driver next runs.

Each control patch has a test in the build graph that applies the patch to a copy of what it mutates and builds the copy, with no run, or a reason it needs the live driver instead.
Where a patch has a build test, a pull request that changes its patch, driver or patched source runs that test.
The required runtime assertion is checked by the driver, not by the build test.

## The tests

- A Go control: `go_control_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl), `control_<driver>_<control>` beside the `go_library` the patch mutates.
  It applies the patch to a copy of the package's sources and embedded files with `patch --batch --forward --fuzz=0 -p1`.
  It takes no fuzz, as neither the drivers' `patch --fuzz=0` nor composed-workflows' `git apply` does, and `--forward`, which no driver passes, refuses a patch the package already holds rather than reversing it.
  A patch that names a file the package does not hold, or that adds or removes a file, fails.
  The copy compiles against the archives of the package's dependencies that the graph already holds, so a run compiles the mutated package alone, not the binary the driver links.

- A TypeScript control: a `ts_control_test` of `bazel/controls.bzl` in `scripts/BUILD.bazel`, a `bun_script_test` that applies the patch in its copy of the tree, then runs the type checks the driver runs, or that the web build a person makes for the driver runs: the dashboard's app program, and for `signin-scopes` contracts and cipher-client first.
  It runs neither the dashboard's bundle build nor, for `signin-scopes`, contracts' `gen:go` and the Go builds after it.

A failure names the control: `control <driver>-<control>: ... does not apply`, or the compiler's error in the build of `control_<driver>_<control>`.

## The inventory

`//scripts:e2e_control_patches` holds every patch under `scripts/e2e/testdata/` and `scripts/e2e/controls/`, at any depth, to one control test, or to a reason in its `excluded` that it has none.
A new control patch fails it until a control test applies it, so a new control cannot skip the check.
A control counts for the patch its apply step reads, not for a patch its runfiles hold: `go_control_test` gives the patch it applies, and `ts_control_test` writes its apply line and a `<name>_patch` target, which the inventory lists, from one `patch` attribute.
A test that carries a patch it never applies names no patch, so the inventory fails it, and the patch counts as uncovered.

| Driver | Controls | Tests |
| --- | --- | --- |
| [`issue-create-clients.sh`](issue-create-clients.md#controls) | `edit-drops`, `mint-authority`, `p0`, `read-beside`, `read-only` | `//packages/envoy/internal/dispatch/api:control_issue_create_clients_*` |
| | `old-constraint` | `//packages/envoy/internal/dispatch/store:control_issue_create_clients_old_constraint` |
| | `settings-drops`, `signin-scopes` | `//scripts:control_issue_create_clients_*` |
| [`issue-create-receiver.sh`](issue-create-receiver.md) | `no-person`, `other-project`, `owner`, `v1-only` | `//packages/envoy/internal/dispatch/api:control_issue_create_receiver_*` |
| | `backfill` | `//packages/envoy/internal/dispatch/store:control_issue_create_receiver_backfill` |
| | `pod-name` | `//packages/envoy/internal/cipher/identity/kubernetes:control_issue_create_receiver_pod_name` |
| | `unknown-off` | `//packages/envoy/cmd/dispatch:control_issue_create_receiver_unknown_off` |
| [`composed-workflows.sh`](composed-workflows.md) | `drop-client-issue` | `//packages/daemon/internal/dispatch:control_composed_workflows_drop_client_issue` |
| | `remove-issue` | `//packages/envoy/internal/dispatch/pmdoc:control_composed_workflows_remove_issue` |
| | `exclusive-ownership`, `plan-before-start`, `management-fence` (ownership read) | `//packages/daemon/internal/record:control_composed_workflows_*` |
| | `silent-holder`, `live-manager`, `skip-acknowledgement` | `//packages/daemon/internal/core/workflow:control_composed_workflows_*` |
| | `fresh-adoption` | `//packages/daemon/internal/admit:control_composed_workflows_fresh_adoption` |
| | `forget-skipped`, `management-fence` (claim end) | `//packages/daemon/internal/workflow:control_composed_workflows_*` |
| | `identity-proxy-start` | `//packages/daemon/internal/workflow:control_composed_workflows_identity_proxy_start` |
| | `nested-ignore-part-cycle` | `//packages/daemon/internal/plan:control_composed_workflows_nested_ignore_part_cycle` |
| | `identity-stale-parent-read`, `upgrade-independent-view` | `//packages/envoy/internal/dispatch/api:control_composed_workflows_*` |
| | `upgrade-unsupported-write` | `//packages/daemon/internal/api:control_composed_workflows_upgrade_unsupported_write` |
| | `apply-caller-create-scope` | `//packages/envoy/internal/dispatch/api:control_composed_workflows_apply_caller_create_scope` |
| [`live-conversation.ts`](live-conversation.md) | `send-order-case1`, `send-order-case3` | `//scripts:control_live_conversation_send_order_*` |

The other patches are listed under `excluded` in the inventory.
The composed-workflows fixture mutations `identity-ready-is-close` and `upgrade-regenerate-step` are applied, built and run by their off-box Go driver cases.
The standalone Chromium driver applies `views-independent-progress` to the Dispatch API and browser test, builds both, and runs against the live processes.
The inventory also excludes `hook-prompt-two-builds-legacy.patch`, which applies only to the archived base, and `daemon-go-job-planted.patch`, which adds two test files.

## Take-in assertions

For each control, run `bash scripts/e2e/composed-workflows.sh --control NAME --evidence-dir DIR`.
The script saves the triggering failure, the patch, and `control.json`.

| Control | Assertion that must fail |
| --- | --- |
| `exclusive-ownership` | Freeing a slot while take-in holds a queued root cannot give that root an independent slot or lifecycle. |
| `plan-before-start` | No default step is recorded before the child has a selected plan. |
| `silent-holder` | An idle architect's claim prevents another tree from reserving the issue without consent. |
| `live-manager` | A ready architect's claim prevents another tree from reserving the issue without consent. |

The holder controls inspect the daemon's durable reservation before Dispatch acts.
The Dispatch holder check remains in force in these two mutants.

## Handover assertions

Run each control with `bash scripts/e2e/composed-workflows.sh --control NAME --evidence-dir DIR`.
The driver applies both `management-fence` patches in the same run.

| Control | Mutation | Assertion text that must appear |
| --- | --- | --- |
| `fresh-adoption` | Use the take-in settlement that creates a new generation. | `handover preservation: saved position, branch, attempt or verdict changed` |
| `management-fence` | Read the environment tree as the managing tree and keep the old architect's claim alive. | `handover management fence: the old manager's late register_plan was not refused` |
| `skip-acknowledgement` | Treat the live architect as having acknowledged without checking its terms. | `handover acknowledgement: a live manager without acknowledgement did not prevent reservation` |
| `forget-skipped` | Suspend the old architect without forgetting its session. Let the environment join and the next architect start proceed without a cleared session. | `handover fresh architect: the taken issue's next architect start resumed the old session` |
