# Control patches

A live proof's negative control is a patch that mutates one rule of the product in a private copy of the tree.
The driver applies it, builds the copy, runs the mutant and requires the proof's named assertion to fail.
When a patch no longer applies, or its mutant no longer compiles, the driver stops at that control, after every step before it ran.
The nightly run of `.github/workflows/e2e.yaml` runs `issue-create-clients.sh` and `issue-create-receiver.sh` with their controls.
`composed-workflows.sh` runs a control only when a person gives it `--control`.
So without the tests below, a broken control shows only when its driver next runs.

Each control patch has a test in the build graph that applies the patch to a copy of what it mutates and builds the copy, with no run.
A pull request that changes the patch, its driver, or the code the patch applies to runs that test, so the break fails the pull request and names the control.
The test runs in the test legs of `ci.yaml`, which select it from the graph like any other test.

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
| | `stale-completion` | `//packages/daemon/internal/api:control_composed_workflows_stale_completion` |
| | `exclusive-ownership`, `plan-before-start`, `management-fence` (ownership read), `both-schedulers` (delivery) | `//packages/daemon/internal/record:control_composed_workflows_*` |
| | `silent-holder`, `live-manager`, `skip-acknowledgement`, `both-schedulers`, `access-bypass` (daemon) | `//packages/daemon/internal/core/workflow:control_composed_workflows_*` |
| | `fresh-adoption` | `//packages/daemon/internal/admit:control_composed_workflows_fresh_adoption` |
| | `forget-skipped`, `management-fence` (claim end), `issue-wide`, `parent-approval` (settlement) | `//packages/daemon/internal/workflow:control_composed_workflows_*` |
| | `parent-approval` (delivery) | `//packages/daemon/internal/daemon:control_composed_workflows_parent_approval_delivery` |
| | `access-bypass` (Dispatch) | `//packages/envoy/internal/dispatch/api:control_composed_workflows_access_bypass_dispatch` |
| | `inherited-repository` | `//packages/envoy/internal/dispatch/api:control_composed_workflows_inherited_repository` |
| [`live-conversation.ts`](live-conversation.md) | `send-order-case1`, `send-order-case3` | `//scripts:control_live_conversation_send_order_*` |

Two patches under those directories have no control test, each for the reason `excluded` gives: `hook-prompt-two-builds-legacy.patch` applies only to the archived base tree, and `daemon-go-job-planted.patch` only adds two test files, so only a new file of one of those names stops it applying, and `go_control_test` refuses a patch that adds files.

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
The live row keeps the old architect's acceptance open at the late `register_plan`, so the ownership-read patch in `record/store.go` is what makes the named assertion fail.
The claim patch in `workflow/take_over.go` leaves the old session off the settlement record, so the transfer never asks to suspend or forget it.

| Control | Mutation | Assertion text that must appear |
| --- | --- | --- |
| `fresh-adoption` | Use the take-in settlement that creates a new generation. | `handover preservation: saved position, branch, attempt or verdict changed` |
| `management-fence` | Read the environment tree as the managing tree and keep the old architect's claim alive. | `handover management fence: the old manager's late register_plan was not refused` |
| `skip-acknowledgement` | Treat the live architect as having acknowledged without checking its terms. | `handover acknowledgement: a live manager without acknowledgement did not prevent reservation` |
| `forget-skipped` | Suspend the old architect and let the environment join and the next architect start proceed without forgetting the old session. | `handover fresh architect: the taken issue's next architect start resumed the old session` |
| `inherited-repository` | Omit the repository write so that the reparented issue resolves to `acme/coordinator` instead of `acme/widgets`. | `handover inherited repository:` |

## Subset assertions

Run each control with `bash scripts/e2e/composed-workflows.sh --control NAME --evidence-dir DIR`.
The `issue-wide` patch changes the manager before the settlement transaction commits, after the normal owner read and step scheduling.
This leaves the transaction able to settle so the case can check who manages the source.
The driver applies both `both-schedulers` patches because the source's scheduler and its delivery each check the pending claim.
The driver applies both `parent-approval` patches because settlement and first-step delivery each read the source's approval.
The driver applies both `access-bypass` patches in the same run because the daemon and Dispatch each check composition.

| Control | Mutation | Assertion text that must appear |
| --- | --- | --- |
| `issue-wide` | Give the claiming tree management of the whole source when the claim settles. | `subset scope: the source manager or its other worker lost control` |
| `both-schedulers` | Let the source scheduler join the branch and deliver its first step while another tree's claim is pending. | `subset single execution: b ran on more than one agent or twice` |
| `stale-completion` | Treat a previous step's worker as the current executor when it reports completion. | `subset completion: a completion without the current task claim was accepted` |
| `parent-approval` | Read the approved parent's gate at claim settlement and first-step delivery. | `subset approval: a pending-approval source task started on the parent's approval` |
| `access-bypass` | Allow a subset claim across independent compositions. | `subset access: an unauthorized contributor started the task` |
