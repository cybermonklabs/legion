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

- A TypeScript control: a `ts_control_test` of `bazel/controls.bzl` in `scripts/BUILD.bazel`, a `bun_script_test` that applies the patch in its copy of the tree, then runs the type checks the driver runs, or that the web build a person makes for the driver runs: the dashboard's app program, pi-shared's program for `history-page-omits-python` and `old-clients-step2-no-failed-reply-notice`, which the stack builds the plugins from, and for `signin-scopes` contracts and cipher-client first.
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
| [`live-conversation.ts`](live-conversation.md) | `send-order-case1`, `send-order-case3` | `//scripts:control_live_conversation_send_order_*` |
| | `history-page-omits-python` | `//scripts:control_live_conversation_history_page_omits_python` |
| | `old-clients-step1-drops-envoy-notice`, `old-clients-step1-goal-mode-twice`, `old-clients-step1-ask-drops-question-notice`, `old-clients-step1-ask-failed-call-completed` | `//scripts:control_live_conversation_old_clients_*` |
| | `old-clients-step2-no-failed-reply-notice` | `//scripts:control_live_conversation_old_clients_step2_no_failed_reply_notice` |

Two patches under those directories have no control test, each for the reason `excluded` gives: `hook-prompt-two-builds-legacy.patch` applies only to the archived base tree, and `daemon-go-job-planted.patch` only adds two test files, so only a new file of one of those names stops it applying, and `go_control_test` refuses a patch that adds files.

The expectation of each c-old-clients control's run lives in its step's table, which `live-conversation.ts --control <name>` reads: [`testdata/old-clients-step1-controls.json`](../testdata/old-clients-step1-controls.json) with `--main-web`, and [`testdata/old-clients-step2-controls.json`](../testdata/old-clients-step2-controls.json) on step 2's flags.
The driver exits 3 only where the run ends as the control's row names, and 2 with the row's lines among its failures otherwise ([Old clients](live-conversation.md#old-clients)).
Step 2's control runs from a checkout of the head with its patch applied, since the stack builds the plugins from it, and with `ANTHROPIC_BASE_URL` set to the model gateway, as the served kit sets it: without the gateway no reply ends on an error, so the failed-reply notice's case fails on another line than the table names and the run exits 2, not 3.

```sh
git apply scripts/e2e/testdata/old-clients-step2-no-failed-reply-notice.patch
ANTHROPIC_BASE_URL="$MODEL_GATEWAY" SESSION_DELIVERY_DISPATCH_BIN="$MAIN_DISPATCH" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --older-dispatch --web-dist "$MAIN_WEB" \
  --web-revision "$MAIN" --control old-clients-step2-no-failed-reply-notice  # expect exit 3
```
