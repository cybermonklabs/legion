- 1: one patch (the review request drops the preceding report reference and its revision) turns both brief tests red at their assertions; both rows name 1.patch. The first-review subtest stays green with the patch, as the words say a first review has no previous report reference.

## Scenario test for the readers' list (FAULTS-01)

# v-review-range: notes of ReviewRange

New test: `packages/daemon/internal/daemon/review_range_dispatch_test.go`,
`TestTheNextReviewRecoversTheRevisionTheReviewBeforeItReadFromThatReviewsDispatchReport`
(target `//packages/daemon/internal/daemon:daemon_test_shard_68`; any shard runs it when selected by name; check_targets.py passes both new rows).

Fixture reused, no new helper: `newAttestationRig` (tasks_attestation_test.go), the fixture
that joins a real Dispatch (the scratch `cmd/dispatch` binary on the private PostgreSQL) with
the daemon and its controlled runtime (`fake.Runtime` workers), and the git-backed GitHub
stand-in; `takeAttestationTask`, `attestationTask.submit` (real Dispatch report route, with
read-back), `readTypedPlan`, `attestationAttempt`, `approveTypedPlan`, `r.ancestor`.
The implementer's two revisions reach the stand-in by `git clone` and `git push` of a real git
process; nothing is seeded in SQL. Gazelle changed no BUILD.bazel file.

## Sentences from the readers' list

1. `[words: run, sentences 1-3]` (a review requests changes at X in Dispatch; the implementer pushes Y; the next review starts from that report outcome).
   - X is a real push (`push`, lines 44-63; line 60 checks GitHub holds the pushed head).
   - The review at X records changes requested through the Dispatch report route: `first.submit(... Verdict "fail", FailedTasks [a], Commit X)` (line 76), and `submit` reads the receipt back from Dispatch; line 80 asserts Dispatch decided that attempt `fail` with that report at X.
   - Dispatch returns the implementer (a new attempt, line 85); Y is a real push on top of X (line 87) and its report goes through Dispatch (line 88); line 91 asserts Y differs from X and X is an ancestor of Y (the range X..Y).
   - The daemon launches the next review on the controlled runtime (`takeAttestationTask` of `review` at revision Y), and line 98 asserts Dispatch links that attempt to the review that asked for changes (`previous_attempt` = the first review's run) with the implementer's new report as its only input; line 102 asserts the delivered request names revision Y.
2. `[words: run, sentence 4]` (read the prior report by its reference).
   - Line 106: the delivered request must carry the preceding report reference (report id and attempt), else the test fails; this is the evidence assertion of the negative control.
   - Line 110: the revision the request states beside that reference must be X. The worker gets no report route (the renderer test asserts the brief names no `/reports/` address), so this stated revision is what the reviewer recovers X from.
   - Line 115: the test follows only that reference, `GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}` through the real Dispatch (with the daemon's broker-traded Dispatch identity; the controlled-runtime worker sends no HTTP request), and requires the report of the first review's exact launch and session, verdict `fail`, failed task `a`.
   - Line 119: the report read by that reference names revision X, the revision the earlier review read before Y.
3. `[words: text, sentence 1]` is shown by lines 106, 110, 115 and 119 above: X is in the request beside the reference, and the earlier authored report, read in Dispatch by that reference, names the same X.
4. `[words: text, sentence 2]` (a first review has no previous report reference): line 72 asserts the first review's delivered request carries no preceding report reference and is bound to X.

## Faults

- The check's negative control names one fault: the preceding report reference is omitted from the next review request.
- Control 1 (existing, `1.patch`) plants it in `writeTaskReviewReport` and proves it only on the two renderer tests; their rows are kept unchanged.
- Control 2 (new, `2.patch`): the brief composer no longer calls `writePrecedingTaskReview`, so the delivered request of the next review carries no preceding report. The new scenario fails at its own line 106, first and only message `the next review request names no preceding review report, so its reviewer cannot recover the reviewed revision <X> from it`, which matches the patch's Expect. Without the patch the scenario passes. `vetall.sh` answers OK for 2.patch.
- 1.patch is not named for the new scenario: its Expect names the renderer tests' messages only, and the scenario's message differs.

## Finds

- None. The product did what each listed sentence says.

## Evidence (local, outside Bazel, private PostgreSQL `faults01-pg` and a private JetStream nats-server)

- `logs/base-1.log`, `logs/base-2.log`: PASS without -race (base-2: 36.9 s, of which 18.9 s built `cmd/dispatch` and 7.0 s booted the Dispatch template).
- `logs/base-race.log`: PASS with -race (39.2 s, of which 17.8 s build and 6.8 s template), no data race; this run used the file before the line-110 assertion required the stated revision.
- `logs/base-3.log`: PASS with -race on the final file (40.7 s, of which 18.2 s build and 7.2 s template, so about 15 s of the test's own work; Bazel supplies the prebuilt binary).
- `logs/patch2-1.log` (no -race, earlier file) and `logs/patch2-2.log` (-race, final file): FAIL at review_range_dispatch_test.go:106 with 2.patch applied; gocases.py: `fail 1 expect-match`; no panic, timeout or skip.
- `logs/gazelle.log`: `bazel run //:gazelle` exit 0, no BUILD.bazel change.
- `logs/check_targets.log`: no failing v-review-range row with the proposed map in place (the failures it lists belong to other checks).
- Not run: a Bazel run on the build cluster (needs a pushed probe ref).
- Build cluster, Bazel (daemon_test_shard_68, the row filter, throwaway refs since deleted): the scenario PASSED in 17.7 s; with 2.patch FAILED in 15.0 s, go_cases reads the case red at the Expect line as its first message.
