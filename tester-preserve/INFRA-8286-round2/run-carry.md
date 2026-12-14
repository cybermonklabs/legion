# Run or carry at ca3b8fb53af3f72dc506696122fef40bfa108572 (INFRA-8286, PR cybermonklabs/legion#9104)

Prior tested head: 3d599f7d14a4b1b5d7ee2ff5b94e84fadc3325e5 (tester round 1). Base moved from legion/INFRA-8516 at 7e8149ba to c0a5a6ac (merge bfed3b33, which brings main 9e78cb99).
Diff 3d599f7d..ca3b8fb5 under packages/envoy: 910 files (104 added, 12 deleted, 794 modified), list in r2/envoy-diff-since-3d59.tsv.
Own commits after the merge: f0296ac7 (docs R10 retention date), 0819663b (census shutdown, R9 release, R10 test holds, acks, R4 envoy-infra), 07f833b5 and ca3b8fb5 (floor test list read).

| Check | Prior qualifying pass | Decision | Reason |
|---|---|---|---|
| a-v-actions | tester pass at 3d599f7d (result f80c5130), controls N-actions-drop-requested-action and N-actions-drop-waiting failed at 3d599f7d | carry | `git diff --name-status 3d599f7d ca3b8fb5 -- packages/envoy/internal/webhook packages/envoy/go.mod packages/envoy/go.sum go.work MODULE.bazel` is empty. The test reads only internal/webhook/githubactions.go's appEvents table and internal/webhook/testdata (octokit tree and App events). It imports only the standard library. |
| a-v-architecture | tester pass at 3d599f7d | run | the base moved and .dispatch/architecture changed (release-engineering.md and others); the added-path set changes with the base |
| l-v-recipients | none (no result at 3d599f7d) | run | no qualifying prior pass |
| l-v-census-handover | none (fail at 3d599f7d) | run | no qualifying prior pass |
| l-v-census-full-reset | tester pass at 3d599f7d | run | census_frontier.go, census_store.go, main.go, listenertest.go and testnats changed |
| l-v-traffic | tester pass at 3d599f7d | run | base merge changed listenertest.Start (copied buckets), the listener's health tick and the bus; 0819663b changed the listener |
| l-v-jsapi | none (fail at 3d599f7d) | run | no qualifying prior pass |
| l-v-acks | none (fail) | run | no qualifying prior pass |
| l-v-floor | none (fail) | run | no qualifying prior pass |
| l-v-census-records | none (fail) | run | no qualifying prior pass |

a-v-actions check words:
:::check{#a-v-actions serves="dispatch://INFRA-8286/spec#b-i-traffic" surface="cli" run="Run the test that this pull request adds for the action list (its name is in the pull request body). Pass: the test reads octokit/webhooks' schema at commit aa80c24a3f55354465b8b1438d33dd5602956d0d and, for each event of the union of the GitHub events that the App's webhook delivers and the events that an approved spec subscribes the App to (workflow_job of dispatch://INFRA-8063), finds every action the schema names in the list in code, and finds no action in the list that the schema does not name for that event. The test names that union of events in code, workflow_job in it." when="before_merge" negative_control="Leave one schema action out of the list in code in a copy: the test fails and names that event and action. In a copy, remove one workflow_job action that the schema names from the list in code: the test fails and names workflow_job and that action."}


External input of a-v-actions: `gh api /apps/legion-envoy --jq '.events|sort'` at round 2 equals round 1's read and the fixture internal/webhook/testdata/legion-envoy-app-events.json (r2/app-events-live.json, r2/app-events-fixture.json).

Independent carry review (scout subagent CarryReview, 2026-12-14): carry stands. Corrections to the reason: the test binary also runs changed code of internal/testnats (TestMain via testnats.Main) and dependencies bus, bustest, cistore, contracts, metrics, whose init functions set only fixed tables and whose Main runs m.Run(); tools/go.mod and tools/go.sum changed and go.work includes ./tools, but every module both share is at envoy's own version, so selection is unchanged. Both controls' controlled lines are unmoved at the new head (githubactions.go:39 check_run with requested_action, :60 workflow_job with waiting). No proposed carry was changed to run.
