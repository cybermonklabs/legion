# Control patches

A live proof's negative control is a patch that mutates one rule of the product in a private copy of the tree.
The driver applies it, builds the copy, runs the mutant and requires the proof's named assertion to fail.
When a patch no longer applies, or its mutant no longer compiles, the driver stops at that control, after every step before it ran.
`composed-workflows.sh` runs a control only when a person gives it `--control`.
So without the tests below, a broken control shows only when its driver next runs.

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

A control builds again only this repository's own packages.
Third-party packages, the standard library and the build's own Go tools are the ones that a build without the control makes.
`_MAIN_IMPORTPATHS` in [`rules_go-control-patch-config.patch`](../../../bazel/patches/rules_go-control-patch-config.patch) tells the two apart by import path, so a new Go module with another prefix needs a line there.
Without it, a control that reaches its library through that module fails: with `the test passed against the mutant`, with `package conflict error` at the link, or in rules_go's analysis.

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
| | `v87-drop-owner-hint` | `//packages/daemon/internal/prompts:control_composed_workflows_v87_drop_owner_hint` |

## The controls without a test

| Driver | Controls without a control test |
| --- | --- |
| `issue-create-clients.sh` | `edit-drops`, `mint-authority`, `p0`, `read-beside`, `read-only`, `settings-drops`, `signin-scopes` |
| `issue-create-receiver.sh` | `no-person`, `other-project`, `owner`, `v1-only` |
| `issue-create-scope.sh` | The receiver's `other-project` and `v1-only`, and `no-refusal`, `skip-v1` |
| [`live-conversation.ts`](live-conversation.md) | `send-order-case1`, `send-order-case3`, `history-page-omits-python`, `old-clients-step1-drops-envoy-notice`, `old-clients-step1-goal-mode-twice`, `old-clients-step1-ask-drops-question-notice`, `old-clients-step1-ask-failed-call-completed`, `old-clients-step2-no-failed-reply-notice` |
| `hook-prompt-two-builds.sh` | `hook-prompt-two-builds-legacy.patch`, which applies only to the archived base tree |

Apply each live conversation control's patch to the source its run builds from, as described in [Live conversation](live-conversation.md).
With `--main-web`, `live-conversation.ts --control <name>` reads the [step 1 control table](../testdata/old-clients-step1-controls.json).
On step 2's flags it reads the [step 2 control table](../testdata/old-clients-step2-controls.json).
The driver exits 3 when the run ends as the control's row specifies.
It exits 2 if the run misses that outcome and includes the row's expected failures in its report. See [Old clients](live-conversation.md#old-clients).

Run the step 2 control from a checkout of the head with the patch applied so the stack builds the mutated plugins.
Set `ANTHROPIC_BASE_URL` to the model gateway so a reply ends on an error and exercises the failed-reply notice.

```sh
git apply scripts/e2e/testdata/old-clients-step2-no-failed-reply-notice.patch
ANTHROPIC_BASE_URL="$MODEL_GATEWAY" SESSION_DELIVERY_DISPATCH_BIN="$MAIN_DISPATCH" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --older-dispatch --web-dist "$MAIN_WEB" \
  --web-revision "$MAIN" --control old-clients-step2-no-failed-reply-notice  # expect exit 3
```
