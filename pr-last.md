**Outcome:** No test, test helper or stand-in server in `packages/daemon` calls or serves an `/api/v1` route of Dispatch, except the lines named below with their reasons. A team can delete an old route without a red daemon test.

**Why:** Teams delete Dispatch's `/api/v1` routes now, and the daemon's tests start a real Dispatch. This is the second and last pull request for INFRA-10568. The first one is #22551.

**Change:**

- The calls that the first pull request left, in 50 test files, go to `/api/v2`.
- Six helpers each hold one address that will move once more. Five are in `dispatch_lists_test.go`: an issue's documents, events, comments and results, and a document's reviews. The sixth, `stepTasksPath` in `step_records_rig_test.go`, holds an issue's step tasks. 135 calls of a real Dispatch use them, so the next move changes one line for each address.
- A call whose `/api/v2` form differs sends and reads the new form. For example, a result is retracted with `PUT /api/v2/results/{id}/state`, and the goal check reads each open question and thread with one `GET /api/v2/me/inbox?waiting_on=anyone`.
- Two tests that delete a task from a plan (`composed_workflows_cancel_last_task_live_test.go`, `project_release_kind_live_test.go`) read the document's token first and send it, because `/api/v2` refuses such an edit without one.
- The stand-ins for Dispatch in `dispatch_board_test.go` and `retained_relist_daemon_test.go` no longer answer `/api/v1`.
- The test of an earlier release's key (`earlier_release_scratch_dispatch_test.go`) writes on `/api/v2` and then puts the kept key on the old route in Dispatch's database, where such a key still is.
- `composed_workflows_qualified_refs_live_test.go` reads the map at `/api/internal/issues/{key}/map`, because INFRA-10569 deletes both older addresses of the map.
- No test is new or switched off. Only the checks in the next list are gone.

**Checks that are gone, because the same check on `/api/v2` stands beside them:**

- In `composed_workflows_qualified_refs_live_test.go`, four reads of `/api/v1`: `v1-steps` (`step-tasks` checks the same), `v1-issue-plan-needs` (`v2-issue-include-plan-needs`), `v1-target-plan-needed-by` (`v2-target-include-blocks`) and `v1-holder-children` (`v2-holder-include-children`).
- The first pull request has the other ones: in `plan_task_size_helpers_test.go`, `check_states_live_ci_from_events_reads_test.go` and `issue_create_scope_live_test.go`, the same call went to `/api/v1` and to `/api/v2`, and the `/api/v2` call keeps its checks.
- In `owner_steps_live_test.go`, `plan_roles_live_test.go` and `composed_workflows_live_test.go`, the repeated search for a document by its slug is now one helper, `documentWithSlug`, which fails as each of them did.

**What still names `/api/v1`, and why:**

The search, from the repository root:

```
git grep -n 'api/v1\b' HEAD -- 'packages/daemon/*.go' | grep -v 'internal/api/contract_\|namespaces\|ateapi/v1'
```

It leaves out Kubernetes paths (`/api/v1/namespaces/…`), the Go package `ateapi/v1` and the daemon's own recorded contracts. It prints 36 lines:

| Lines | File | Reason |
|---|---|---|
| 6 and 2 | `composed_workflows_v87_copy_live_test.go`, `composed_workflows_v87_preplan_writer_live_test.go` | They drive an older Dispatch, built at `0031d91331`, which serves no `/api/v2` for these calls. |
| 5 | `composed_workflows_capture_test.go` | Text that names the calls of an older build's own helpers (`4803fa099a`). |
| 12 and 1 | `scratch_dispatch_lines_test.go`, `role_holders_real_sessions_live_test.go` | Log lines that a real Dispatch wrote, kept as recorded. |
| 1 and 1 | `internal/store/plan_ratings_way_back_test.go`, `internal/store/step_variant_way_back_test.go` | Error texts that an earlier daemon stored. |
| 2 | `earlier_release_scratch_dispatch_test.go` | SQL that puts a kept key on the old route, where the earlier release kept it. It calls nothing. |
| 4 | `architect_world_live_test.go`, `goal_context_recovery_live_test.go`, `project_release_kind_live_test.go`, `provider_capacity_native_slot_test.go` | `PUT /api/v1/projects/{key}/default-repository`. `/api/v2` has the same act in `PATCH /api/v2/projects/{key}`, as `default_repository`. INFRA-10470 deletes the old route and moves these four calls with it. |
| 1 | `internal/dispatch/api_calls_test.go` | INFRA-10463's file. It answers `404` to such a call and serves nothing. |
| 1 | `internal/dispatch/client.go` | A comment in product code. |

Outside the Go files, `packages/daemon` names `/api/v1` only in text that calls nothing: recorded answers and log lines with their READMEs, changelog fragments and comments in migrations.

`scripts/e2e/goal-context-reader.ts`, which `goal_context_reader_live_test.go` runs, still names three addresses under `/api/v1`. They are the ones that `packages/pi-shared/src/goal-context.ts` reads in production, and the proof compares them with those reads. INFRA-10464 moves that code and deletes those routes, so the three lines move there.

**Proven by:** every Bazel target that runs a changed test, and the live proofs that can run on a build machine. At the head of this pull request, 180 of 183 targets pass. The table below names each run and its commit, and the list below names what fails.

**Not proven:** `project-release-kind` and `goal-check-live` with a model did not run. The first needs a kind cluster, and the second a model. I compared their calls with the `/api/v2` document and with the calls of the tests that ran. `TestQualifiedReferencesAcrossTwoDispatchBuilds` does not reach the lines that this change moved, as the list below says.

These fail:

- The target `daemon_step_models_chain_test` fails on `main` `454c76d704` too, in the same place, also when it runs alone: a planner's step still counts as running after 30 seconds. With this change on the older `main` `d61a40279a` it passed. It fails since #22009. `main` has the revert since `f31eeba27c`, which this branch does not hold yet.
- `daemon_test_shard_19`: `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost` fails on `main` `05d81a8b1c` too, in two of two runs (`20270102T061454Z-05d81a8b1ce1-0b3d` and `20270102T061454Z-05d81a8b1ce1-4504`).
@@LAST28@@
- `role-holders-real-sessions.sh` fails on `main` too, at the same line: the daemon does not start a task claim within 3 minutes (`role_holders_real_sessions_live_test.go:1389`). Its steps before that one pass.
- `TestComposedWorkflowReturnLifecycleLive` fails on `main` too, in the same five cases with the same messages. Four wait for `issue.pull_request_attribution_changed`, which does not come. In the fifth, Dispatch refuses a plan in which no task checks work.
- `TestQualifiedReferencesAcrossTwoDispatchBuilds` runs today's Dispatch beside an older build, `c53f728e1e`. All three of its cases stop because the older build cannot start: it reads the table `search_builtin_ranking`, which #19958 deleted on `main`. I did not run it on `main` without the change. On a scratch commit that puts the table back, the older build starts and one case passes. The other two stop when the older build answers `500` to its own write, because its SQL names a column that `main` has deleted. This change moved no call to the older build. On the same scratch commit, a control reads the map of one issue at `/api/v2` and at `/api/internal`, and the two answers are the same.

## Verification

Each command ran on the remote test runner at a pushed commit. The commits of this pull request start at `5c1a12f0d4`.

| What | Commit | Result |
|---|---|---|
| Every target of a changed test, the `//scripts` proofs and `//:gazelle_test` | `2945402b0f`, the head of this pull request | 180 of 183 pass, in run `20270102T061941Z-2945402b0fb9-cd3e`. The list above names the other three. |
@@LASTROWS@@
| The same targets | `2aaf30800f`, before the review | 182 of 183 pass. The other one is `daemon_step_models_chain_test`. |
| `go vet` of `internal/daemon`, with and without `-tags e2e`, and `gofmt -l` | `2945402b0f` | clean |
| `goal-context-reader.sh` | `6f445f7fea` | passes |
| `goal-context-recovery.sh` | `38d2c414aa`, an earlier state of both pull requests, merged into `main` `a779e9f5e1` | passes |
| `goal-check-live.sh --stage-only`, with `gh` 2.106.0 | `6f445f7fea` | passes |
| `TestQualifiedReferencesAcrossTwoDispatchBuilds`, with the older build `c53f728e1e` | `a9259afe8a` | fails in its three cases: the older build does not start |
| The same test, with the deleted table put back, and a control that reads the map at both addresses | `b022c6144f`, a scratch commit on `a9259afe8a` | one case passes, two stop at a `500` of the older build. The control passes. |
| `TestComposedWorkflowsOutsideRed`, `TestComposedOutsideGrantDeliversVerifiedClose`, `TestComposedOutsideScopedWakeReachesWorkerReceipt`, the three `TestFrozenApprovedVersion…Live`, `TestParentWaitsWithoutAChildInputLive`, `TestHandoffRecordIdentityControls` and `TestTheRoleHolderProofReadsTheHeadsRequestLine` | `38d2c414aa`, merged into `main` `e610be0517` | pass |
| `role-holders-real-sessions.sh` | `38d2c414aa`, merged into `main` `a779e9f5e1`, and `main` `454c76d704` | fails on both, at the same line |
| `TestComposedWorkflowReturnLifecycleLive` | `38d2c414aa`, merged into `main` `e610be0517`, and `main` `454c76d704` | fails on both, in the same five cases |

Chain: this pull request starts from `INFRA-10568/first` (#22551) at `5c1a12f0d4c07b6d27e141a072ca2916c12da006`. Its base becomes `main` when #22551 is on `main`.

INFRA-10463's open work changes `issueOfDispatchPath` in `dispatch_board_test.go` too. The two give one small conflict there.

Checks: `dispatch results --issue INFRA-10568` at `2945402b0fb9ba9d3664a39f41a0534b71a39228`. The issue has no Verification document, so that command lists no check.
