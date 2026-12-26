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
  It applies the patch to a copy of the package's sources and embedded files with `patch --batch --forward --fuzz=0 -p1`.
  It takes no fuzz, as neither the drivers' `patch --fuzz=0` nor composed-workflows' `git apply` does, and `--forward`, which no driver passes, refuses a patch the package already holds rather than reversing it.
  A patch that names a file the package does not hold, or that adds or removes a file, fails.
  The copy compiles against the archives of the package's dependencies that the graph already holds, so a run compiles the mutated package alone, not the binary the driver links.

A failure names the control: `control <driver>-<control>: ... does not apply`, or the compiler's error in the build of `control_<driver>_<control>`.

## Run tests

A `go_control_run_test` of [`bazel/controls.bzl`](../../../bazel/controls.bzl) goes further: it links the patched library, or the patched sources of a `go_test` it names as its library (one that sets `control_sources = True`), into a test and that test's data binaries, runs the test, and passes only when the run fails and prints each of the control's message lines.
Analysis refuses one whose tags, services or env differ from the test it runs; the end-to-end run tests also take their test's size and deadline (`E2E_SIZE`, `E2E_DEADLINE`).
`//scripts:e2e_control_runs` holds every patch under `packages/daemon/internal/agentsession/e2e/controls/` to such a test: it fails for a patch with only an apply or compile test, and it fails unless it refuses a planted patch that no test runs.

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

Twelve patches under those directories have no control test: `settings-drops` and `signin-scopes` of `issue-create-clients.sh`, which its driver applies when it runs; `send-order-case1`, `send-order-case3`, `history-page-omits-python`, `old-clients-step1-drops-envoy-notice`, `old-clients-step1-goal-mode-twice`, `old-clients-step1-ask-drops-question-notice`, `old-clients-step1-ask-failed-call-completed` and `old-clients-step2-no-failed-reply-notice` of `live-conversation.ts`, which a person applies to the tree a control's run builds from ([Live conversation](live-conversation.md)); `hook-prompt-two-builds-legacy.patch`, which applies only to the archived base tree; and `daemon-go-job-planted.patch`, which only adds two test files, so only a new file of one of those names stops it applying, and `go_control_test` refuses a patch that adds files.

The expectation of each c-old-clients control's run lives in its step's table, which `live-conversation.ts --control <name>` reads: [`testdata/old-clients-step1-controls.json`](../testdata/old-clients-step1-controls.json) with `--main-web`, and [`testdata/old-clients-step2-controls.json`](../testdata/old-clients-step2-controls.json) on step 2's flags.
The driver exits 3 only where the run ends as the control's row names, and 2 with the row's lines among its failures otherwise ([Old clients](live-conversation.md#old-clients)).
Step 2's control runs from a checkout of the head with its patch applied, since the stack builds the plugins from it, and with `ANTHROPIC_BASE_URL` set to the model gateway, as the served kit sets it: without the gateway no reply ends on an error, so the failed-reply notice's case fails on another line than the table names and the run exits 2, not 3.

```sh
git apply scripts/e2e/testdata/old-clients-step2-no-failed-reply-notice.patch
ANTHROPIC_BASE_URL="$MODEL_GATEWAY" SESSION_DELIVERY_DISPATCH_BIN="$MAIN_DISPATCH" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --older-dispatch --web-dist "$MAIN_WEB" \
  --web-revision "$MAIN" --control old-clients-step2-no-failed-reply-notice  # expect exit 3
```
