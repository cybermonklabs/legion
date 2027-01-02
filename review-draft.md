**Approved at `84b6fc4112afe8742fc174e6369f217b77972009`.** I read the whole change, `git diff 7d3247d7...84b6fc41`. Its last three merges of `main` leave each line of this change as it was, apart from two test files and a list that had conflicts. I read those by their remerge diff. This head also takes three lines of `my-answers-head-v2.json` from #22344, which repair `main`. Nothing is left that holds the merge.

Applied from the base at 7d3247d78c8bfb026adb207dc365b44744758675: AGENTS.md, CONTRIBUTING.md, ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/internal/dispatch/store/README.md

## What I checked

- **The task:** the marks `check-narrowings` and `contract-read-side` are gone with the code they marked, and so is Dispatch's part of `design-gate-rows`. Only the mark of `file-search-roll-repair` is gone; its repair stays. The daemon's rows and filters stay for the task `daemon-step`, as the architect decided.
- **Stored values:** at 01:51Z on 2 January, Dispatch's production database held the old step in 0 of 30 projects, 0 of 2,333 design gates and no document. None of its 338 project events names it.
- **Tests:** I read the log of each run. The runs at earlier heads count here, because no line of this change moved since, and the merges solved only three test files by hand, whose packages ran again.

| Head | What ran | Passed | Job |
| --- | --- | --- | --- |
| `0d9e3904` | `store`, `inbox`, `issuetree`, `refs`, `reviewer`, `workflowstore`, `asof`, the daemon's `internal/api` | 90 of 90 | `legion-rt-j5pkv` |
| `0d9e3904` | the API suites `documents`, `plain`, `artifacts`, `sight`, `requests`, `graph`, `access` | 74 of 74 | `legion-rt-n8mk7` |
| `f4ae16b6` | the other API suites, and `cmd/dispatch` | 262 of 264 | `legion-rt-ptcb9` |
| `06531145` | `store`, `cmd/dispatch`, `api/tests/inbox`, `asof` | 251 of 252 | `legion-rt-h52b5` |

Three tests failed in these runs, and none of them through this change:

- `TestASyncThatADeposedDaemonStartedAnswersNoOtherCaller` fails on `main` alone too, since #15120. #22215 repairs it.
- `TestAgreementsOfTwoBuildsStandBesideEachOther` passed each of its checks, but took 66.7 s of its 60 s beside 263 other targets. Its target passes alone at `f4ae16b6` (slowest part 51.9 s, Job `legion-rt-hhvt8`), at `main` `25088415` (56.9 s, Job `legion-rt-cbkf6`), and in the run at `06531145` (51.6 s).
- `TestShutdownAtADeploymentsGraceWaitsForAWriteReleasedAfterTheExitDeadline` failed on `main` since #22056. #22318 repaired it, and this head holds the repair.

- **Check `c-values-kept`:** passes, in tester-11's results `02f40bd2` at `f4ae16b6`, beside v91.0.0 and v102.6.0, whose four controls fail as they should, and `8c1dbf2c`, carried to `06531145`. The architect carries it to this head. I agree: no line of this change moved, and none of the 14 migrations that `main` brought names `projects`, `design_gates` or `artifacts`. The rollback floor moved to a build of v102.0.0, which lies between the two releases.
- **`ci`:** @@CI@@
- **Two audits** (security and correctness, and structure) read `0d9e3904`, and a fresh reader read `5065e48e`. Their findings are fixed, or they are in the list below.
- **Threads:** none are open. **Departures from the plan:** the daemon's part left, and the architect recorded why on the task.

## Smaller findings, for the issue's next change

None of them holds this merge. Seven are at their lines. Two are not in the diff or cover several files:

- `displaymodel/advice.go:78` and `api/core/issue_design_gates.go:5` still list `decisions` in the answers `SupersededApprovalGate` and `IssueDesignGate`. No answer can hold it now. They can go with `steps-write-admits`.
- If `20270101052003` stops on a document, its advice can change which document counts as the issue's decisions document, or the address of that document. Production has no such document.
