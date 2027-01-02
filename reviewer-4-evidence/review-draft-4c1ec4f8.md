# Draft of the review of #20257 at 4c1ec4f8 (NOT submitted)

Range: whole change `7d673cb7486be17e5f5c2b1422fa38d57c8835c2...4c1ec4f8028b55e7bec0210ad3302390b2928fe6`. Read in full at `ed48b3d2`, then `ed48b3d2..4c1ec4f8`.

Applied from the base at 7d673cb7486be17e5f5c2b1422fa38d57c8835c2: AGENTS.md, STRATEGY.md, ARCHITECTURE.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/internal/dispatch/store/README.md, .dispatch/architecture/dispatch-delivery.md

## Done, with its evidence

- **Merge efb43b5e:** the change's 1,434 added and removed lines are those of `ed48b3d2`, but for the alignment of one map entry in rows.go (sorted lines compared with `comm`). The hand resolution keeps both sides.
- **Repair 4c1ec4f8:** read whole (11 files, +275 -38). Both findings are answered:
  - issuecomment-8299894792 (App id): readAppID, namedApp, and the upsert that keeps a known id. Meets spec v12. Answer: issuecomment-8301198485.
  - issuecomment-8299925689 (stall undoes a stored answer): writes of a verdict and of `unresolved` alone take no lock and no one-second limit. Answer: issuecomment-8301198967.
- **Cluster run 20270102T061252Z-4c1ec4f8028b-beb9, read from its own pod.log and run-record.json:** commit 4c1ec4f8, 67 targets, 63 PASSED, 4 FAILED: store_down_files_3, _5, _10 and store_generated_sql_test. Each of the four ran out of its own time. No failed range contains 20270101063132 or 20270101063133. store_generated_sql_test compared nothing, so it has to pass in the rerun: this change edits sqlfunctions_generated.go.
- **GitHub at 06:57Z:** MERGEABLE, no review thread, `ci` in progress. `git merge-tree` with main 18b283ff099c: no conflict.

## Open before a verdict

- FinalDeepReview and FinalStructureAudit on `ed48b3d2..4c1ec4f8`.
- implementer-4's rerun of the four targets, and the control on 5419d0b3 (the new stall tests with the old triggers, which must fail).
- tester-4's c-values-kept at 4c1ec4f8 beside v102.3.0 and v102.0.0. Dispatch held no result for this head at 06:53Z.
- PR body: "Not proven" says that no run with two builds had this head. It needs the tester's result once there is one.
