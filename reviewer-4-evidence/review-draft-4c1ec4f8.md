# Draft of the review of #20257 at 4c1ec4f8 (NOT submitted)

Range: whole change `7d673cb7486be17e5f5c2b1422fa38d57c8835c2...4c1ec4f8028b55e7bec0210ad3302390b2928fe6`. Read in full at `ed48b3d2`, then `ed48b3d2..4c1ec4f8`.

Applied from the base at 7d673cb7486be17e5f5c2b1422fa38d57c8835c2: AGENTS.md, STRATEGY.md, ARCHITECTURE.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/internal/dispatch/store/README.md, .dispatch/architecture/dispatch-delivery.md

## Done, with its evidence

- **Merge efb43b5e:** the change's 1,434 added and removed lines are those of `ed48b3d2`, but for the alignment of one map entry in rows.go (sorted lines compared with `comm`). The hand resolution keeps both sides.
- **Repair 4c1ec4f8:** read whole (11 files, +275 -38). Both findings are answered:
  - issuecomment-8299894792 (App id): readAppID, namedApp, and the upsert that keeps a known id. Does NOT meet spec v12 in two cases, see `final-findings.md`. Answer: issuecomment-8301198485.
  - issuecomment-8299925689 (stall undoes a stored answer): writes of a verdict and of `unresolved` alone take no lock and no one-second limit. Answer: issuecomment-8301198967.
- **Cluster run 20270102T061252Z-4c1ec4f8028b-beb9, read from its own pod.log and run-record.json:** commit 4c1ec4f8, 67 targets, 63 PASSED, 4 FAILED: store_down_files_3, _5, _10 and store_generated_sql_test. Each of the four ran out of its own time. No failed range contains 20270101063132 or 20270101063133. store_generated_sql_test compared nothing, so it has to pass in the rerun: this change edits sqlfunctions_generated.go.
- **GitHub at 06:57Z:** MERGEABLE, no review thread, `ci` in progress. `git merge-tree` with main 18b283ff099c: no conflict.

## Decision of the architect, 07:07Z

dispatch://INFRA-10507/comment/cacae1bf-73e2-4fdb-9836-5e4edb2dee9a

- The head stays at 4c1ec4f8. The App id's repair comes in a small pull request of its own by implementer-4, which I review. INFRA-10507 does not close before it is on `main`. Spec v12 stays as written.
- The lock's rule stays.
- The review must name the App id as OPEN and carried by that pull request, with both cases (PR comment 8301428924).

## Results so far at 4c1ec4f8

- Both audits are done. Smaller findings: PR comment 8301429280.
- Control: run 20270102T065248Z-5419d0b336f9-001d fails both stall tests with the old triggers (implementer-4's message of 07:05Z; I have not read its log).
- tester-4's message of 07:08Z, before its report: recovery against a late receipt 18 of 18 right beside v102.3.0 and v102.0.0; three writes stopped for 1.3 s, 30 of 30 as the older build alone. No verdict yet.

## Open before the approval

- DONE: `ci` is green at 4c1ec4f8 (read 07:10Z), MERGEABLE.
- tester-4's report with its three launches, and the result of c-values-kept at 4c1ec4f8.
- implementer-4's rerun of store_generated_sql_test and store_down_files_3, _5, _10.
- PR text: the ended recovery is corrected (07:09Z). The two open cases of the App id are not named there yet.

## State at 07:55Z

- DONE: the rerun 20270102T070544Z-4c1ec4f8028b-0ea3, 4 of 4 passed (read from its pod.log). So all 67 targets have passed at 4c1ec4f8.
- DONE: the PR text names the two open cases of the App id. Left: the start of "Not proven", with tester-4's result.
- OPEN: c-values-kept. tester-4 (07:37Z) runs four more plays that its fresh reader asked for: real builds that post `action_required`; a confirmation that stays open while the receipt of the same attempt arrives; four processes of two builds; the older build alone without the triggers, as the control.
- Smaller, for the review body: tester-4 finds that a process has one connection at the journal's lock, not two as the header of migration 20270101063133 says. The header is on the safe side, and no behaviour depends on it.
