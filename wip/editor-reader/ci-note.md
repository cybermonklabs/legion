**The red `ci` at b31ab9a339 comes from `main`, not from this pull request.** CI tested the merge with `main` at 82bd605b21. This change touches `packages/proof-editor`, one Go test and one test patch in `packages/dispatch/e2e`, and no file of `packages/dispatch/web`.

| Failed target | Cause on `main` | Repair |
|---|---|---|
| `//packages/dispatch:typecheck_app`, the one failure of `ci` | `Timeline.tsx` uses `size="compact"`, which the shared switch no longer has | on `main` since 6b8ce1623e |
| `bun_test_web_wide` | colours of the milestones in the timeline | 7afa4bbe10 is on `main` and names this fault. Not run again |
| `bun_test_web_main_features_issue-page_spec-filter` | a cut link text in `spec-decided-by.test.ts` | #22512, open |
| `e2e_full_shard_1076` | `e2e/fixtures/timeline-plans.json` is on `main` and in no Bazel list, so the shard does not find it | none found |
| `e2e_full_shard_1060` | `issue-page-q.e2e.ts:699`, the Plan view draws no step. Cause not known | none found |

The last three fail in the same way in the runs of two other pull requests, `INFRA-10574/bundle-address` (run 53258415200) and `legion/INFRA-10575` (run 53258383470).

A second run of the job would test the same merge again. The next merge of `main` into this branch brings the repair of `typecheck_app`.
