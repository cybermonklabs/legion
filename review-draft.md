**Approved at `065311455e179b527f2a48b2558a5c247f216bc5`.** I read the whole change, `git diff d9b6809d...06531145`. I read the merge before this one by its remerge diff. The last merge leaves each line of this change as it was at `f4ae16b6`, and its one conflict, the list `lock_form_migrations.txt`, keeps the names of both sides. Nothing is left that holds the merge.

Applied from the base at d9b6809d0373cd7b44bd37901733079e5c4ac5c2: AGENTS.md, CONTRIBUTING.md, ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/internal/dispatch/store/README.md

## What I checked

- **The task:** the marks `check-narrowings` and `contract-read-side` are gone with the code they marked, and so is Dispatch's part of `design-gate-rows`. Only the mark of `file-search-roll-repair` is gone; its repair stays. The daemon's rows and filters stay for the task `daemon-step`, as the architect decided.
- **Stored values:** at 01:51Z on 2 January, Dispatch's production database held the old step in 0 of 30 projects, 0 of 2,333 design gates and no document. None of its 338 project events names it.
- **Tests:** I read two logs of runs at `0d9e3904`. The set with the migrations passes, 90 of 90 targets (Job `legion-rt-j5pkv`): `store`, `inbox`, `issuetree`, `refs`, `reviewer`, `workflowstore`, `asof` and the daemon's `internal/api`. Seven API suites pass, 74 of 74 (Job `legion-rt-n8mk7`): `documents`, `plain`, `artifacts`, `sight`, `requests`, `graph` and `access`. Both still count here, because the merge solved only two test files by hand, in `issuestate` and `legion`. At `f4ae16b6` I read the log of the API set (Job `legion-rt-ptcb9`): 262 of 264 targets pass, `issuestate` whole. Of the two that fail, `TestASyncThatADeposedDaemonStartedAnswersNoOtherCaller` fails on `main` alone too, since #15120, and #22215 repairs it. @@SLOW@@ @@STORE@@
- **Check `c-values-kept`:** passes at this head, in tester-11's result `8c1dbf2c`. It is carried from the runs at `f4ae16b6` (`02f40bd2`) beside v91.0.0 and v102.6.0, whose four controls fail as they should. I checked that no line of this change moved since, and agree with the carry.
- **Two audits** (security and correctness, and structure) read `0d9e3904`, and a fresh reader read `5065e48e`. Their findings are fixed, or they are in the list below.
- **Threads:** none are open. **Departures from the plan:** the daemon's part left, and the architect recorded why on the task.

## Smaller findings, for the issue's next change

None of them holds this merge. Seven are at their lines. Two are not in the diff or cover several files:

- `displaymodel/advice.go:78` and `api/core/issue_design_gates.go:5` still list `decisions` in the answers `SupersededApprovalGate` and `IssueDesignGate`. No answer can hold it now. They can go with `steps-write-admits`.
- If `20270101052003` stops on a document, its advice can change which document counts as the issue's decisions document, or the address of that document. Production has no such document.
