# Findings at c6fbda69 (tester and reviewer), joint pass, no verdict here

One message to the implementer, per plan v29 step 11. Bar: spec v39, Verification v36 (plan v33).

## A. Tester at c6fbda69 (by Bazel label, Verification v36; controls with go test, `-count=1`)

**Where the runs ran.** The c-guard tests ran by Bazel label at c6fbda69 itself: api_test_shard_11 to _16 in two Jobs of three labels (runs 20261225T122609Z-c6fbda69d2d1-50ac and -6d45), and shards 8 to 13 in one six-label 32Gi Job (run 20261225T131228Z-c6fbda69d2d1-3726; 7 CPU and 32Gi, as in the failing run at 0e1fb601). Six labels is the shape of the Job in which the single walk test failed the cap at 0e1fb601. This one ran lighter: its labels took 24.7-47.7 s, against 51.6-116.1 s there. So the cap is shown by both Jobs, the three-label one included. The harness times a case about 2.3 s above test.xml (72.22 s against 69.96 s at 0e1fb601), which still leaves every new test far under 45 s. Each named test was read in its shard's test.xml. The controls and a clean go test run ran at scratch ref 7913ff23 (scratch/INFRA-9372-tester-ci4), which is c6fbda69 plus main's last .github/ci-images.yaml, the one file `git diff --stat c6fbda69 7913ff23` lists. The runner starts PostgreSQL and NATS only with that file (INFRA-9954), and every log shows them.

**Run-or-carry** (h12/run-carry.md). c-guard runs: the commit is its test file, and its rows move to the three new tests. c-senders-skip, c-message-replay, c-no-route-closes and c-edge-frames carry from 0e1fb601. Verification v35 and v36 change only which label runs c-senders-skip, c-message-replay and c-edge-frames: the shard labels I already used there. c-no-route-closes is unchanged since v31. An independent reader confirmed that nothing in the commit reaches those carries. The diff is the guard test file alone. It adds two top-level tests and a method, and no var, const, type, init or TestMain. outbox, routes and cmd/listener compile no api test file. Two tests are added in the guard file, so each api test after it in file order moves two labels: the delete test from 10 to 12 and the sweep test from 39 to 41. The sweep test did not run at its new label at c6fbda69; its carry rests on the diff reaching no code it runs. That changes which label holds them, not their code.

**c-guard by label at c6fbda69**, each case under the cap:

| test | label | 3-label Job | 6-label Job |
|---|---|---|---|
| TestEveryCommentRouteRefusesAnOwnerlessComment | api_test_shard_11 | 28.88 s | 12.59 s |
| TestEveryCommentRouteAnswersAnOwnerlessCommentsShortIDAsMissing | _12 | 25.56 s | 11.48 s |
| TestEveryCommentRouteAnswersAMessagesIDAsNoRowAndRefusesItsCopy | _13 | 18.65 s | 5.52 s |
| TestTheReferenceReadsSkipAnOwnerlessComment | _15 | 4.61 s | |
| TestAShortIDSkipsAnOwnerlessComment | _16 | 1.98 s | |

All labels passed. The clean go test run (5 passed, 0 failed, 0 skipped) took 20.67 s, 22.02 s, 15.81 s, 10.10 s and 5.53 s. At 0e1fb601 the single walk test took 72.2 s in a six-label Job and 36.27 s alone.

**c-guard controls.** All 28 (V34's 25 as 27 mutations, plus k14b) were each applied alone at 7913ff23, with the named tests run, then reversed and the tree checked clean. Every one makes a test fail, with no build error and nothing skipped, at the row it names, in the test that now holds that row (h12/ledger-c6f.tsv):
- Only the first walk test: k08, k12, k13, k14, k14b, k15, k16, k18, k19, k20 and k25.
- Only the third: k17, k21, k22, k22x, k23a, k23b and k24. The expected rows of k17, k21, k23a and k23b all fail under the third test, where those subtests moved.
- The first and the third: k01, k02 and k09.
- k11 (the guard refusing an id no row has) fails the second and third tests and passes the first.
- k07 fails all three, since each builds the walk that checks the route sets. k10 fails all four tests it runs.
- k03, k04 and k05 fail the reference-reads test, and k06 fails the short-id test.
- An extra, from my cross-check: k06w is control 6 (itemPrefixCandidates without the skip) run against the second walk test, at 7913ff23 (run 20261225T131240Z-7913ff239db8-0210). It fails TestEveryCommentRouteAnswersAnOwnerlessCommentsShortIDAsMissing at ownerless_comment_walk_test.go:318 (answerShortIDs). For example, `DELETE /api/v1/comments/{id} of 1ba1981d` (the post's 8-character short id) answers 403 THREAD_FORBIDDEN in place of the route's not-found answer. So that test's short-id rows can fail.

**Carried checks** (results at 0e1fb601 by label, controls as before): c-senders-skip (outbox_test_shard_2 5.40 s, api shards 10, 39 and 5; all 36 controls at 60fe69f9), c-message-replay (shard 6), c-no-route-closes (routes_test) and c-edge-frames (listener_test_shard_14). At c6fbda69 the delete test also passed in api_test_shard_12 (1.00 s).

**Findings.** None of mine at this head. The case-cap finding is closed: R1's split holds every new test under 45 s alone and under the cap in its shard.

**CI at c6fbda69.** The pull request is a draft, so `ci` was skipped (run 51785554937) and tested nothing. private-names passed.

## B. Reviewer at c6fbda69 (read by SHA per decision 03ea3827; source only, nothing run)

Head `c6fbda69d2d1b9c48e77da0e13e2e27306f037cf`, one test-only commit over `0e1fb601`; only `api/ownerless_comment_guard_test.go` changes, and `api/ownerless_comment_walk_test.go` is untouched.

**No finding on the split.**

- The single walk test becomes three top-level tests, as Verification v35 names them: `TestEveryCommentRouteRefusesAnOwnerlessComment` (reads, body policy, repeated key, refusals under each credential public and private, the `/api/v2` document's code, marks, the session's answers, other routes), `TestEveryCommentRouteAnswersAnOwnerlessCommentsShortIDAsMissing` (`answerShortIDs`), and `TestEveryCommentRouteAnswersAMessagesIDAsNoRowAndRefusesItsCopy` (`answerAsMissing` public, `holdWrites`, then `answerAsMissing` private, and the three race subtests).
- Each test builds its own fixture and walk (the walk constructor holds the route-set check, so each test checks the route sets), takes its own start with the new `walkStart`, and ends with its own `requireUnchangedSince` over its own sends. No moved phase reads anything an earlier phase set: `newOwnerlessWalk` gives each the post, the reply, the steps and the as-of time.
- The private round of the message ids keeps its own `madePrivateUntilHeld`. The race subtests moved whole. The marks and their event window stay in the first test; in the other two the window is empty, which is right, since they write no marks.
- The doc comments split with their phases.
- Verification v35's names match the code. What is left for this head is run evidence, not reading: each new test passing the 60 s cap in its shard label, and each c-guard control failing in the test that now holds its row (C10 in the second; C16 and C20-C23 in the third; the rest in the first).
