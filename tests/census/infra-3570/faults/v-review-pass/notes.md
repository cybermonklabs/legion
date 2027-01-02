# v-review-pass (and v-review-pass-combined): fault controls

Each patch below is for v-review-pass; the rows of v-review-pass-combined name the same patch.
The two checks differ only in version: their text, run and negative control are the same words, so both name faults 1, 2 and 3.

- 1: mutant 1.patch; the workflow read takes a failed review report as a pass once a GitHub approval of the reported head was submitted after the report (the round decided by GitHub's reviews, as spec v129 has it). Only the person's approval comes after the failed report, so it ends the first round: `review-pass-first` fails at "the authored failure did not retain its original verdict or held acceptance" with Decision pass. The patch changes only the read: Dispatch still stores the decision fail, and the
  implementer still gets the failed report back, so in the joined test the round does not really end (see 3).
- 2: mutant 2.patch; the review round's wait counts merge-only checks as running checks. One patch, two control rows: `review-pass-merge-only` fails because the second round of the first run waits for merge-window and Dispatch verification (checks_pending, report decision waiting), and `TestReviewChecksUseTheBoundHeadEvenAfterMerge` fails at "only the H2 merge check remains".
- 3: mutant 3.patch; the same words where the decision is made. A reviewer's failed report waits
  (api/issues/task_reports.go); the review settle (workflowstore SettleReviewChecks) decides a waiting fail as a
  pass once a GitHub approval of the reported commit was submitted after the report; the check-state settle also
  runs for a waiting fail (api/delivery/check_states_publish.go); and an approval owes the issue's check states
  (delivery/window_github_readiness_events.go), so the settle runs at once. The person's approval after the fail
  then ends the first round: Dispatch stores the decision pass, the implementer never gets the failed report
  back, and in the merge-only arm owner acceptance is released and launched at H. Both joined arms fail first in
  requireFailureHolds, with "Dispatch stored the failed report's decision as pass"; the merge-only arm names the
  owner launch at H as well. In the ci-ok arm the GitHub stand-in requires ci-ok and H has no ci-ok run, so
  readiness still holds acceptance (text 7); the stored pass and slot a on its first attempt show the round ended.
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

The second review runs in the reviewer's session. Where the runtime gives it to the reviewer's process, as on
check-cases and #23528, F takes that process's next delivery; where the runtime starts a new process that
resumes the session, as main does since #23339 (start each review round at the commits of its task), F attaches
to it through the fixture's restartedWorker. secondReviewer (:237-290) follows the runtime's launches, not a
version, and the checks at :112-115 hold on both paths. The words do not say which process runs the round.

## Words and reader items to assertions

| Words part | Assertion in F |
| --- | --- |
| text 1: A goes back to its implementer with the failed report | :80-83 (a new attempt of a in the same implementer session, findings hold the failed report) |
| text 2: no GitHub approval decides the step | App approval while the reviewer runs: :66-69; the person's approval after the fail: :76 -> :292-332 (stored decision fail, read decision fail, report kept, acceptance not ready, no owner launch, a not ended early) |
| text 3: run 1, only merge checks remain at H2 | :130 -> :422-428 (one reading at H2, reason merge_checks_pending, checks Dispatch verification and merge-window) |
| text 4: the pass ends the round, owner acceptance starts on the work | :130 -> :429-433 (the pass stands); :135 -> :383-409 (the architect's session gets the acceptance launch of A at H2 with the pass as input) |
| text 5: the request for changes and the dismissal leave the report | :138-142 -> :429-433 (same report, same standing), :159-160 (the acceptance attempt does not move), :155-157 (the dismissed App review is read by node) |
| text 6: the remaining merge checks are still reported | :162-166 (after merge-window passes, reading still names Dispatch verification) |
| text 7: run 2, ci-ok holds review readiness | :130, :142, :146 -> :422-436 (reason checks_pending, checks ci-ok, pass not standing, acceptance not released); :147 -> :334-371 (Dispatch stored H2's readiness under known rules with ci-ok not completed); no owner launch: :128, :133, :144, :148 -> :373-381 |
| text 8: the round ends on the pass once readiness is reported for the same pull and revision | :149-154 (after ci-ok passes, the same review stands, reading checks_complete at H2). Owner acceptance after ci-ok: only in the full arm on #23528 (newtests-pr23528/, requireOwnerStart after :154); see Finds 1 |
| run: stand-in requires merge-window, the engine drives the round, A has three steps | fixture: :175-235 (reviewPassJoinedStart), composedReviewGitHub in the existing composed file |
| run: App approval while the reviewer runs at H, fail at H, a person approves H | :58-76 |
| run: second round pass at H2, then request for changes and dismissal | :86-115 (:109 -> :237-290), :129, :138-141 |
| run: at the report H2 is blocked with merge-window running and Dispatch verification queued; merge-window passes later | :98, :122-126, :162-166 |
| run: second run with ci-ok queued in place of those checks | :118-120, :143-157 |
| reader item 1 (round one at H) | :58-84 |
| reader item 2 (round two at H2, acceptance, GitHub updates, merge checks after merge-window) | :107-142, :159-167 |
| reader item 3 (ci-ok arm: no owner acceptance before and while ci-ok is queued, after the GitHub updates) | :128, :133, :144, :148, :435; the first prompt after ci-ok: full arm on #23528 only (Finds 1) |
| reader item 4 (fault 1 ends the round early; fault 2 and acceptance waits) | fault 1 (1.patch and 3.patch): :292-332 observes the stored decision of the failed report, the owner launch, slot a against its first attempt and the acceptance slot for 10 s after the first bad reading; 3.patch fails there first with the stored decision pass and, in the merge-only arm, the owner launch at H; fault 2: :426 first, then :390 (acceptance does not start in 20 s) |

## Controls

Build cluster, round 5: probe refs with the final file, one run per row. Each test.log from the artifacts was
checked with gocases.py against the patch's own Expect. Times are the test's own, under Bazel with -race. Each
line gives the build run id and the sha256 of its artifacts.tar.gz.

Bases:
- check-cases: eff142a16868, with F only (sha256 8bec614b61226c18ca27ceb4e37de3f56386a1a9560cef13dd9f75cc699db287).
- main: aeb5d83dd172, with the same F and the two parts and rows below.
- PR #23528: head 1675579f4817, with F plus the full ci-ok arm (newtests-pr23528/).

| Run | Base | Result | Build run |
| --- | --- | --- | --- |
| merge-only arm, no patch | check-cases | pass, 24.3 s; the reviewer's process got the second review | 20270102T134907Z-f85ac755b503-7afe, sha256 6f8b08b3f64981caa5873e7eed5d7994f765def8fc4260794f72e0e727148912 |
| ci-ok arm, no patch | check-cases | pass, 32.1 s | 20270102T134907Z-f85ac755b503-a95e, sha256 1d90ce69a2de33bf1cb949abffd37ba52659874cc79e6e103f3e3ecfc2635d46 |
| merge-only arm, no patch | main | pass, 22.5 s; the runtime started process 2 of the reviewer's claim for the second review, and F attached to it | 20270102T134907Z-b67c5456ff23-4264, sha256 c801bb5f56b4a836584d0fb7284ed6983808298061a94b03d86538b2ae758c9d |
| ci-ok arm, no patch | main | pass, 29.2 s; the same, with process 3 | 20270102T134906Z-b67c5456ff23-216d, sha256 d33d02ba4e8396744b4a439d9abd0d6848b53f194671e8db65055b43cc5795ad |
| merge-only arm, 1.patch | check-cases | fails first at F:76 (:324) with the Expect; stored decision fail, read decision pass, no owner launch; 23.1 s | 20270102T134907Z-d9081a1046c5-e626, sha256 739b2d502227e6ac1a8c9f4e769988e57e17e310318ac5574b0a8cb2bd921b37 |
| ci-ok arm, 1.patch | check-cases | the same as the merge-only arm, 23.8 s | 20270102T134907Z-d9081a1046c5-2682, sha256 43d402b9d60ef436750aa099bed23c066a23137dbb397f2aa9b24c0d3fc51568 |
| merge-only arm, 2.patch | check-cases | fails first at F:130 (reading at :426, Reason:checks_pending with both merge checks), then the decision at :431, then F:135 (acceptance does not start in 20 s); 39.7 s | 20270102T134907Z-e71afa3b252c-d9ac, sha256 58c1757f12e5987da6d3a196fbe78616a2d5f9ca18a95e4b72347a3089f37ad7 |
| merge-only arm, 3.patch | check-cases | fails first at F:76 (:324) with the Expect; owner acceptance launched at H, stored decision pass, slot a on its first attempt, the acceptance slot holds the launched attempt; 14.3 s | 20270102T134907Z-f8d722303e58-bdd0, sha256 182c02a6af609bba9448f56b44e7ce48c6814dfdf8dba9af25874618c3a4dd7a |
| ci-ok arm, 3.patch | check-cases | fails first at F:76 (:324) with the Expect; stored decision pass, slot a on its first attempt, no owner launch (ci-ok is required and H has no ci-ok run); 21.6 s | 20270102T134907Z-f8d722303e58-5e5e, sha256 38cfbcc09e1a3bf8cb5e76682365741defb060852538ac1f2eb674c1e7ddd4d0 |

No run had a panic, timeout, skip or absent case.

Rows (both maps):
- treatment rows for both new tests;
- control 1 and control 3 rows for both tests;
- a control 2 row for the merge-only test.
The ci-ok arm has no control 2 row: 2.patch changes how merge-only checks are classified, and that arm runs no
merge-only checks. 1.patch and 3.patch fail with different messages: under 1.patch Dispatch stores the decision
fail, and under 3.patch it stores pass.

### With PR #23528 (fix of Finds 1, open)

The full ci-ok arm is in newtests-pr23528/. It also requires owner acceptance after ci-ok passes
(requireOwnerStart after :154). At head 1675579f4817 the PR has the readiness repair compare each stored
readiness read with the CI record when the CI intake raises a head's evidence generation
(delivery/window_github_readiness_repair.go compareReadinessWithCI, woken on
cievents.WindowEvidenceChannel). The control pr23528/4.patch removes the repair's call to
compareReadinessWithCI, which brings back the behaviour before the PR. It goes into the census when #23528 is
on main.

| Run | Result | Build run |
| --- | --- | --- |
| merge-only arm, no patch | pass, 25.4 s | 20270102T134907Z-2091b251dfc6-1009, sha256 f65400a3ee372c4a324765e7b1ee9644350b153b4f7c8e228eaead8f4e7e5821 |
| full ci-ok arm, no patch | pass, 39.7 s | 20270102T134907Z-2091b251dfc6-5a2a, sha256 db4654d5c763ea11a7a59f535212eec97c26e28e13cfbe64ea26ab07e489729c |
| merge-only arm, 1.patch | fails first at F:76 with the Expect, stored decision fail, 23.3 s | 20270102T134907Z-896c84e1bf6b-f4a3, sha256 480cd1fd5bbf63750406e6291b48ed1948ee4d1e013063ba1b69e421a110cb82 |
| full ci-ok arm, 1.patch | fails first at F:76 with the Expect, stored decision fail, 22.2 s | 20270102T134906Z-896c84e1bf6b-4b9e, sha256 79995b32f57266c22111607a08076013dd212d7e8c7ba525972539ff4486985e |
| merge-only arm, 3.patch | fails first at F:76 with the Expect, owner launch at H, stored decision pass, 15.5 s | 20270102T134906Z-031abe7fa4f1-915b, sha256 b4b816b688fcee4caa32a2238f0e88970b69dd191b769ef8b7148bd52b17f058 |
| full ci-ok arm, 3.patch | fails first at F:76 with the Expect, stored decision pass, 22.1 s | 20270102T134907Z-031abe7fa4f1-564a, sha256 0bafedb8e371575ee8e60ed458f921c8247520d6c91096284d5b3ea7425c4278 |
| full ci-ok arm, 4.patch | fails first at the owner-start wait after ci-ok passes (:155 -> :390) with the Expect, 49.9 s | 20270102T134907Z-f52a6c303479-5d2a, sha256 7501110c5f8836dda4171c3bcacdfbfdcafdd81a78676f52b1dc537bd611dae8 |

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
