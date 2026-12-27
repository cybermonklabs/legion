# Check applicability

Run `LEGION_OMP_PATH=/path/to/omp CHECK_STATES_E2E_CASES=applicability bash scripts/e2e/check-states.sh`.
The group uses the real Dispatch server, its results route, state settler and merge bot, the listener, the daemon, a run-owned database and broker, and the GitHub stand-in.
The merge-window worker is a real process built from the checkout, with a real git origin for both fixture repositories, and the bot's land-mode writes go through a broker and GitHub stand-in.
The tester is a real Oh My Pi process under `legion worker-shim`, with a scripted model stand-in (the tester pane).
When it starts, the pane checks that `LEGION_OMP_PATH` names an absolute path to an executable Oh My Pi, that `bun` is on `PATH`, and that the checkout has `node_modules`.
The driver records results and a test handoff with the real `dispatch` command under that pane's registered session, then releases its `handoff_complete` call.
The run does not show a tester's model recording results on its own.
The group's project is `ACME`, and Dispatch files its issues in `acme/legion`; the pane tests `named`'s first part, `legion/<key>.a` in `acme/legion`.
Each row has its own issue and Verification document; `k6` names the first branch, `k7` names the second branch only in `acme/infra`, and `k1` names no branch.
Before opening an `acme/infra` pull request, the driver links its URL to the issue through Dispatch.
The daemon's record holds each issue's spec step of the design gate opened, as an issue in testing has it, since the merge bot reads that gate before it stages or lands a pull request.
For `unnamed-gates`, the driver restarts Dispatch with the merge bot in land mode and the stand-in's branch rules requiring `merge-bot` from the bot's App.
It first deletes the window reconcile's record of its current five-minute period (`duty_passes`), so the restarted Dispatch reads those rules at once, where a deployment reads them at its next period, and the row waits until it has.

| Row | Input | Assertions |
| :--- | :--- | :--- |
| `named` | Open the two named branches in `acme/legion` and `acme/infra`, and the second branch name in `acme/legion`. | The results route compares `k6` only with the first head and `k7` only with the second; Dispatch and the daemon hold sets `[k6]` and `[k7]` respectively; neither holds the other named check's state; the same second branch name in `acme/legion` holds `[k1]`, not `k7`. |
| `no-branch` | Record a pass of `k6` at the first named head and none of `k7` at the second. Open and close a third pull request on an unnamed branch. | `k1` compares with both named heads throughout and includes the third head while it is open. `k1` answers no. The named heads keep their stored sets and comparisons. `k6` answers yes and `k7` answers no. |
| `merge-order` | Record a pass of each named check at its head and a `k1` pass at the unnamed head. Merge the named heads in each order on separate issues. | Both named checks retain their heads and passing answers. `k1` lists all three heads and keeps its pass at the unnamed head. The results route identifies each merged head. |
| `one-function` | Record passes for the named checks at their heads and for `k1` at an unnamed head, then retract each named pass. | The results route compares `k1` with all three heads. Dispatch and the daemon store `k1` only at the unnamed head. The merge bot records each passing pull request as a group member and leaves each named one out for `issue_results_not_passed` after its pass is retracted. |
| `no-interim` | Open a third, unnamed branch with no result for `k1`. | Dispatch lists all three heads for `k1`. Only the unnamed branch is a subject, and it answers no for `no_result`. |
| `unnamed-gates` | Pass both named checks and fail `k1` on two unnamed branches, one in each repository; run the real bot in land mode. | Both named pull requests actually merge into their real git origins; after those merges, both unnamed pull requests remain unmerged and real groups leave them out for `issue_results_not_passed`. |

The `Dispatch verification` writer's checks of `one-function` and `no-interim` belong to the later writer case group.

## Controls

Plant each fault alone in product code; do not change the driver or its fixtures.

| Row | Fault | Required failure |
| :--- | :--- | :--- |
| `no-branch` | Make applicability depend on the number of open pull requests. | `k1` loses the named heads from its comparison when the third pull request opens. |
| `no-branch` | Flip the results route's answer of a check that names branches while its reader holds three or more open heads of the issue. | The row fails at `named-answers`: the named checks' sets and compared heads hold, and their answers do not. |
| `merge-order` | Compare a branchless check with no head while another pull request is open. | `k1` loses its compared heads. |
| `one-function` | Give the merge bot's gate a different branch rule. | The group's membership or the retraction's `issue_results_not_passed` differs from the state sets. |
| `named` | Store a named check's state at a head on another branch. | The stored or daemon state at that head contains the foreign check. |
| `no-interim` | Make Dispatch's results route pass `k1` with no result. | A `k1` subject fails the assertion that it answers no for `no_result`. |
| `unnamed-gates` | Make branchless checks gate nowhere. | A pull request with failing `k1` actually merges; the row fails at `unnamed-merged`. |

The later writer case also plants a decision that omits `k1` from the unnamed head and requires the posted check run to fail that control.
