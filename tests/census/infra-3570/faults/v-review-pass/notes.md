# v-review-pass (and v-review-pass-combined): fault controls

Each patch below is for v-review-pass; the rows of v-review-pass-combined name the same patch.
The two checks differ only in version: their text, run and negative control are the same words, so both name faults 1 and 2.

- 1: mutant 1.patch; the workflow read takes a failed review report as a pass once a GitHub approval of the reported head was submitted after the report (the round decided by GitHub's reviews, as spec v129 has it). Only the person's approval comes after the failed report, so it ends the first round: `review-pass-first` fails at "the authored failure did not retain its original verdict or held acceptance" with Decision pass.
- 2: mutant 2.patch; the review round's wait counts merge-only checks as running checks. One patch, two control rows: `review-pass-merge-only` fails because the second round of the first run waits for merge-window and Dispatch verification (checks_pending, report decision waiting), and `TestReviewChecksUseTheBoundHeadEvenAfterMerge` fails at "only the H2 merge check remains".
- The map's `none` treatment row for TestComposedWorkflowsLive with no case is removed from both files: each case of that test runs in a target of its own, and the four review-pass cases already have bazel rows on their own targets.

## Joined scenario test

The twin checks have the same words, so they share one test file:
packages/daemon/internal/daemon/composed_review_pass_joined_live_test.go (F below). The file has one test
function for each run of the words, because one composed rig cannot carry both runs in 60 s:

- TestAReviewPassWithOnlyMergeChecksLeftStartsOwnerAcceptanceLive (run 1, the merge-only arm), Bazel target
  //packages/daemon/internal/daemon:composed_review_pass_merge_only_joined_test
- TestAReviewPassWaitsForQueuedCIOKBeforeOwnerAcceptanceLive (run 2, the ci-ok arm), Bazel target
  //packages/daemon/internal/daemon:composed_review_pass_ci_ok_joined_test

Each arm keeps one issue, one task A (implementer, reviewer, owner acceptance), one implementer session and
one reviewer session through both rounds. It runs the real Dispatch, the daemon, the controlled runtime and
the git-backed GitHub stand-in of the composed fixture (composedOutside, composedReviewGitHub). The first
round is reimplemented in F, so fault 1 fails at a line of F, not in the existing composed file.

## Words and reader items to assertions

| Words part | Assertion in F |
| --- | --- |
| text 1: A goes back to its implementer with the failed report | :80-83 (a new attempt of a in the same implementer session, findings hold the failed report) |
| text 2: no GitHub approval decides the step | App approval while the reviewer runs: :66-69; the person's approval after the fail: :76 -> :237-265 (decision fail, report kept, acceptance not ready, no owner launch, a not ended early) |
| text 3: run 1, only merge checks remain at H2 | :130 -> :355-361 (one reading at H2, reason merge_checks_pending, checks Dispatch verification and merge-window) |
| text 4: the pass ends the round, owner acceptance starts on the work | :130 -> :362-366 (the pass stands); :135 -> :316-342 (the architect's session gets the acceptance launch of A at H2 with the pass as input) |
| text 5: the request for changes and the dismissal leave the report | :138-142 -> :362-366 (same report, same standing), :159-160 (the acceptance attempt does not move), :155-157 (the dismissed App review is read by node) |
| text 6: the remaining merge checks are still reported | :162-166 (after merge-window passes, reading still names Dispatch verification) |
| text 7: run 2, ci-ok holds review readiness | :130, :142, :146 -> :355-369 (reason checks_pending, checks ci-ok, pass not standing, acceptance not released); :147 -> :267-304 (Dispatch stored H2's readiness under known rules with ci-ok not completed); no owner launch: :128, :133, :144, :148 -> :306-314 |
| text 8: the round ends on the pass once readiness is reported for the same pull and revision | :149-154 (after ci-ok passes, the same review stands, reading checks_complete at H2). Owner acceptance after ci-ok: only in the full arm on #23528 (newtests-pr23528/, requireOwnerStart after :154); see Finds 1 |
| run: stand-in requires merge-window, the engine drives the round, A has three steps | fixture: :175-235 (reviewPassJoinedStart), composedReviewGitHub in the existing composed file |
| run: App approval while the reviewer runs at H, fail at H, a person approves H | :58-76 |
| run: second round pass at H2, then request for changes and dismissal | :86-114, :129, :138-141 |
| run: at the report H2 is blocked with merge-window running and Dispatch verification queued; merge-window passes later | :98, :122-126, :162-166 |
| run: second run with ci-ok queued in place of those checks | :118-120, :143-157 |
| reader item 1 (round one at H) | :58-84 |
| reader item 2 (round two at H2, acceptance, GitHub updates, merge checks after merge-window) | :107-142, :159-167 |
| reader item 3 (ci-ok arm: no owner acceptance before and while ci-ok is queued, after the GitHub updates) | :128, :133, :144, :148, :368; the first prompt after ci-ok: full arm on #23528 only (Finds 1) |
| reader item 4 (fault 1 ends the round early; fault 2 and acceptance waits) | fault 1: :237-265 observes the owner launch, slot a against its first attempt and the acceptance slot for 10 s after the first bad reading; fault 2: :359 first, then :323 (acceptance does not start in 20 s) |

## Controls

Build cluster, round 2 (probe refs with the final file; gocases.py on each test.log of the artifacts;
times are the test's own under Bazel with -race):

| Run | Ref base | Result |
| --- | --- | --- |
| merge-only arm, no patch | check-cases 4106ff4601e0 | pass, 24.5 s (run 20270102T122349Z-fd33a4992c88-d362) |
| ci-ok arm, no patch | check-cases 4106ff4601e0 | pass, 31.1 s (run 20270102T122349Z-fd33a4992c88-be31) |
| merge-only arm, no patch | main 608de48389e6 | pass, 23.3 s (run 20270102T122349Z-ff1ad1ab7ce1-5110) |
| ci-ok arm, no patch | main 608de48389e6 | pass, 30.1 s (run 20270102T122349Z-ff1ad1ab7ce1-1848) |
| merge-only arm, 1.patch | check-cases | fails first at F:76 with the Expect message (Decision:pass), 21.8 s (run 20270102T122349Z-ac96c63c871a-99d4) |
| ci-ok arm, 1.patch | check-cases | fails first at F:76 with the Expect message (Decision:pass), 22.9 s (run 20270102T122349Z-ac96c63c871a-d6b1) |
| merge-only arm, 2.patch | check-cases | fails first at F:130 (reading at :359, Reason:checks_pending with both merge checks), then the decision at :364, then F:135 (acceptance does not start in 20 s), 43.7 s (run 20270102T122349Z-01ac43024b87-6d03) |

No run had a panic, timeout, skip or absent case. Logs: logs/cluster2/ and logs/cluster2/art/.

Rows: treatment rows for both new tests; control 1 rows for both; a control 2 row for the merge-only test.
The ci-ok arm has no control 2 row: 2.patch changes the classification of merge-only checks, which that
arm does not run.

### With PR #23528 (fix of Finds 1, open)

The full ci-ok arm, which also requires owner acceptance after ci-ok passes (requireOwnerStart), is in
newtests-pr23528/ on that PR's head a28dce7ec0e8. A new control, pr23528/3.patch, returns RecordHead to the
code before the PR. It goes into the census when #23528 is on main:

| Run | Result |
| --- | --- |
| merge-only arm, no patch | pass, 24.6 s (run 20270102T122528Z-e298571cc4ad-53f2) |
| full ci-ok arm, no patch | pass, 35.6 s (run 20270102T122526Z-e298571cc4ad-c1c8) |
| both arms, 1.patch | fail first at F:76 with the Expect message (runs 20270102T122528Z-689a3470dc42-7fe6, 20270102T122527Z-689a3470dc42-f0e5) |
| full ci-ok arm, 3.patch | fails first at the owner-start wait after ci-ok passes with the Expect message, 51.4 s (run 20270102T122528Z-6e3cdbfdf0ae-2dda) |
| existing case review-pass-ci-ok | pass, 14.3 s (run 20270102T122153Z-a28dce7ec0e8-65b3) |

Logs: logs/cluster3/, logs/cluster/pr23528-existing-ci_ok.log.

## Finds

1. On check-cases and main, owner acceptance does not start when ci-ok passes after Dispatch has stored
   H2's readiness with ci-ok queued. Open PR #23528 builds the wake, so by the CI lead's rule this is not a
   gap and gets no row; the ci-ok arm on check-cases stops at the checks_complete reading and the full arm
   waits for #23528 on main. Evidence: logs/diag4-ci-ok.log and
   logs/evidence-diag4-ci-ok/. After ci-ok completes, only the CI lane's durables take the event. The CI lane
   records the window's view (packages/envoy/internal/dispatch/delivery/ci_event_intake_window.go:43, :71;
   delivery/window_event_checks.go:168-170) and never invalidates the stored readiness:
   invalidateWindowReadiness (delivery/window_github_readiness_events.go:392) runs only from
   delivery/window_apply.go:523 and :544, for envelopes on the main intake, and the readiness check-run
   envelope comes only from a listener of an older release (packages/envoy/internal/contracts/normalize.go:111-114).
   A covered read owes no retry, so the next read is the periodic sweep, every five minutes
   (delivery/window_github_readiness_sweep.go:30, invalidation at :343-360).
2. Later find: where ci-ok's event lands during a readiness read, the read stores nothing and the repair
   retries one minute later; the status event itself makes no read due under unknown rules
   (delivery/window_github_readiness_events.go:577-583, :612-615; delivery/window_github_readiness_repair.go:197-204,
   :253). Evidence: logs/diag-ci-ok.log, logs/evidence-diag-ci-ok/.
3. Timing under load: the first readiness store after the person's approval of H2 took 1.2 s on the build
   cluster, and 4.9 s, 7.2 s and once more than 20 s on the loaded pod (review-node verification reads about
   7 s apart; logs/diag3-ci-ok.log). F waits up to 30 s (:27).

## Non-test edits

- packages/daemon/internal/daemon/test_parts.bzl: two composed parts, so each arm is its own Bazel target
  with the composed fixture's environment and the 60 s deadline.
- scripts/proof-selection.tsv: two rows, since each test must name the target that runs it
  (scripts/proof_selection_test.py).

Checks: `bazel run //:gazelle` leaves no diff (the package's tests use a kept glob);
scripts/proof_selection_test.py passes; tests/census/infra-3570-work/check_targets.py reports nothing on
these rows; `go run ./tools/uncomment -check` on F lists nothing.
