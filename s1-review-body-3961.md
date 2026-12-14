## For the reviewer

**Outcome:** The daemon starts acceptance with one `owner-step` notice to its owner, without a second `phase-finished` notice.
**Why:** The extra `phase-finished` notice wakes the architect after every move even when the next role already has its task (INFRA-8378).
**Change:**
- Stop writing `phase-finished` notices and finish old queued rows of that kind without publishing them.
- Keep the issue's open pull requests and their heads in acceptance starts and resends.
- Refresh the current pull-request heads when an older queued acceptance is delivered.
- Keep handoff records readable and update the role guidance with the daemon change.

**Proven by:** PostgreSQL-backed workflow, record and outbox tests.
**Not proven / risk:** c-step-wake is pending the architect's correction of the retro scenario. New-head checks are pending. If an old owner-step publishes before the upgrade but its phase-finished row is still queued, the new release drops that row. The old owner-step did not name pull-request heads; a later re-tell supplies them.
**Size at `8a5d2336`, against integration base `abc7d87c`:** 66 files, +1,277 / −423, as GitHub reports for the pull request.

## Before and after

The acceptance-move base control found two notices; the head test requires one owner-step and passed. The base rejected neither form of a new retired notice, while the head test passed its rejection and old-row delivery checks. The retry control at base omitted both pull-request heads; the head test requires both.

The approved size check below measures four directories. The separately changed retro skill decreased from 7,981 to 7,963 bytes.

This slice implements S1 of `plan-INFRA-8378.md` and the INFRA-7064 answers rows `INFRA-5734` and `P-daemon-047`.

## Verification

- Base controls: the workflow test failed on two acceptance notices; the record test failed because retired notices were accepted; the old-row test received both the retired notice and its positive owner-step; the retry test lacked both PR/head pairs.
- At `ff2edf93`, the four named workflow, record and daemon tests passed with `-race` against a session-owned PostgreSQL 18 container.
  `go test -p 8 -count=1 -race ./internal/workflow ./internal/record ./internal/daemon -run '^(TestNoMoveSendsPhaseFinishedAndOwnerStepStartsTheAcceptance|TestARetiredNoticeKindIsNeverWritten|TestAnOldRowOfARetiredKindFinishesUnpublished|TestResentOwnerStepNamesAllOpenPullRequestsAtTheirHeads)$' -v`
- At `ff2edf93`, the 53 selected changed test functions passed with `-race`: admission 2, API 2, daemon 20, record 3, store 2 and workflow 24. One rollback test first failed because it constructed a retired notice; it passed after the test built that historical row directly.
- The review-fix tree passed 60 named regression and census tests with `-race` against PostgreSQL and NATS (`daemon-go-dft8s`); the owner-step control below ran separately. The later changes reflow seven prompt files and remove one blank Go source line.
- At `ff2edf93`, two head mutations failed as intended: omitting the handoff lost `Handoff: plan version 1`, and adding an acceptance notice produced two notices. The hosted `owner-steps` proof includes a real-Dispatch deletion control.
- `TestAnOldRetiredControllerNoticeFinishesUnpublished` passed at head and failed at base when the retired controller notice was published beside its positive control.
- Three rollout controls failed against pre-fix production code and passed at head: `TestOwnerStepDeliveryNamesTheCurrentPullRequestSet`, `TestRepairOfAnAcceptanceRunNamesAllPullRequestHeads`, and `TestARetiredFutureNoticeDoesNotDelayTheNextNotice`.
- The new `no pulls were named` case of `TestOwnerStepDeliveryNamesTheCurrentPullRequestSet` failed against the earlier implementation because it appended `Current Pull request: none.` to a reason with no pull-request line (`daemon-go` red control `s1-review-owner-none-red`). The corrected code passed all seven cases with `-race`, including the old-head and no-open-pulls controls (`daemon-go-wbdhv`, patch sha256 `78367c9f4bd1f0bda90d1a272a3d4fe7a521eca66e87095352c5f402835f2a4e`).
- On the review-fix tree, `go build`, `go vet -tags=e2e` and golangci-lint v2.15.0 with `--new-from-rev=8d2eb38266121b187acf5710b430b5fb2e18a838` passed for the seven touched daemon packages (`daemon-go-4qlv5`).
- At `ff2edf93`, `bazelisk run //:gazelle` passed.
- The line-break checker on the 12 changed guidance files found 1,032 diagnostics at integration base `abc7d87c` and 959 on the temporary merged reflow tree, with zero new findings on changed lines. Its control flagged a two-sentence line, exited 1 and stayed quiet on the split-line case. A separate comparison confirmed all seven reflowed prompt files retain their non-whitespace text and none grew; it accepted a space-to-newline control and rejected changed wording and added whitespace. Six files kept their byte counts; `roles/planner.md` shrank by one byte when its extra final newline was removed. The newline test failed before that removal; all ten prompt tests then passed with `-race` (`daemon-go-47zx8`).
- c-step-wake is pending the architect's correction of the retro scenario. At `8a5d2336`, the named workflow test and its owner-step control passed with `-race` (`daemon-go-qlvjg`). Deleting the plan handoff made the named test fail at its final read with HTTP 404 while the owner-step control passed (`daemon-go-wftwm`, mutation patch sha256 `6591579c770c2cdfc0ef0674265c689f5e2971e44f20871b70cdae0a3e519038`).
- Hosted `owner-steps` and `stage1-skeleton` passed at `1b120f61` ([owner-steps](https://github.com/cybermonklabs/legion/actions/runs/48894983328), [stage1-skeleton](https://github.com/cybermonklabs/legion/actions/runs/48894983201)). `TestOwnerStepsLive` read the handoffs back from real Dispatch after the walk; its `control-handoff-deleted` was observed. The reflow head needs its own hosted runs.
- The workflow unit test reads each handoff through its Dispatch-route stand-in. Hosted `owner-steps.sh` remains an additional real-Dispatch proof.

### Hardening ledger

- `workflow/no_phase_finished_test.go`: the named test's stand-in and read-back are present at `8a5d2336`. Its test passed and its deletion control failed as intended; the separate hosted proof remains.
- `record/owning_architect_parentless_test.go`: the test for routing `phase-finished` was removed because retired rows no longer reach notice routing. `TestAnOldRowOfARetiredKindFinishesUnpublished` and `TestAnOldRetiredControllerNoticeFinishesUnpublished` check that boundary with positive published notices.

**Threads:** 0 resolved, 0 unresolved.
**Fast-follow:** none.
**Chain:** targets `legion/INFRA-8378`, the issue's integration branch.

## Contract change census

Search: `git grep -n 'NewOutboxRow(\|RetiredNotice(\|AcceptancePart(' -- packages ':!*_test.go'`.

- `record.NewOutboxRow` refuses a new `phase-finished` notice after normal payload validation. Existing rows remain decodable. **Rollout:** its callers ship with it in the daemon's Go module, without a shim; old queued rows stay readable.
- `daemon.deliverNotice`, `controllerNotice` and `reholdNotice` finish an old `phase-finished` row without publishing it. `earlierNoticeFor` does not let that row delay a later notice. **Rollout:** the new `record.RetiredNotice` helper and every caller ship together in that module, without a shim; old rows finish unpublished.
- `workflow.AcceptancePart` exposes the pull-request line for a task. `daemon.ownerStepCurrentPulls` reads it to refresh a queued owner-step before publication. **Rollout:** the new helper and its caller ship together in that module, without a shim; existing owner-step rows remain decodable and are refreshed on delivery.

### Prompt and skill size, base and head

The checker is the `size-check.py` file attached to INFRA-8378. The head below is a local, temporary merge of the PR head into its integration base; this measures the files that would land without merging the PR branch. To reproduce it, merge the base and PR head in a temporary workspace and use that merge commit as `--head`.

`python3 size-check.py --repo . --base abc7d87cc9895afeb52951022a883f3075caaa26 --head 39793bd11b0aef9bc315e42aef9a3534034c797b --size-only`

The check measures the daemon prompt directory and the architect, controller and worker skill directories. S1 has no named passage from the size table. The control moved a named passage within those directories, grew a prompt and added a skill file; the check reported all three and exited 1. The only changed retro-skill file was checked separately.

```text
historical wr15: 70 bytes
historical wr21: 112 bytes
historical wr23: 109 bytes
historical ac-pr-merged: 1253 bytes
historical ac-pr-missing: 834 bytes
historical ac-update: 2943 bytes
historical wc-update: 3126 bytes
historical acc-squash: 306 bytes
historical ctl-51: 96 bytes
historical wakes-awaiting: 290 bytes
historical esc-17: 211 bytes
historical total: 9350 bytes
packages/daemon/internal/prompts/BUILD.bazel	2318	2318	
packages/daemon/internal/prompts/common_part_test.go	4816	4816	
packages/daemon/internal/prompts/controller_test.go	1177	1177	
packages/daemon/internal/prompts/go/architect-common.md	91024	89873	
packages/daemon/internal/prompts/go/architect-root.md	14488	14488	
packages/daemon/internal/prompts/go/architect.md	4022	4022	
packages/daemon/internal/prompts/go/claude-mechanics.md	2565	2565	
packages/daemon/internal/prompts/go/controller-headless.md	2801	2801	
packages/daemon/internal/prompts/go/controller-interactive.md	1002	1002	
packages/daemon/internal/prompts/go/implementer.md	9236	9236	
packages/daemon/internal/prompts/go/merger.md	4802	4784	
packages/daemon/internal/prompts/go/planner.md	597	597	
packages/daemon/internal/prompts/go/reviewer.md	12615	12615	
packages/daemon/internal/prompts/go/sub-owner.md	2448	2448	
packages/daemon/internal/prompts/go/tester.md	6944	6944	
packages/daemon/internal/prompts/go/worker-common.md	39211	39211	
packages/daemon/internal/prompts/prompts.go	11260	11260	
packages/daemon/internal/prompts/prompts_test.go	12244	12244	
packages/daemon/internal/prompts/roles/architect-root.md	26441	26265	
packages/daemon/internal/prompts/roles/architect.md	23079	23079	
packages/daemon/internal/prompts/roles/controller-root.md	5711	5711	
packages/daemon/internal/prompts/roles/core/common.md	2888	2888	
packages/daemon/internal/prompts/roles/core/implementer.md	7473	7410	
packages/daemon/internal/prompts/roles/core/oracle.md	771	771	
packages/daemon/internal/prompts/roles/core/planner.md	5719	5719	
packages/daemon/internal/prompts/roles/core/reviewer.md	8255	8255	
packages/daemon/internal/prompts/roles/core/tester.md	8316	8316	
packages/daemon/internal/prompts/roles/implementer.md	15110	14942	
packages/daemon/internal/prompts/roles/mechanics/headless.md	16401	16383	
packages/daemon/internal/prompts/roles/mechanics/interactive.md	1834	1834	
packages/daemon/internal/prompts/roles/merger.md	40399	40381	
packages/daemon/internal/prompts/roles/planner.md	11169	10934	
packages/daemon/internal/prompts/roles/reviewer.md	18017	18017	
packages/daemon/internal/prompts/roles/tester.md	12501	12501	
packages/daemon/internal/prompts/roles_test.go	3061	3061	
skills/legion-architect/SKILL.md	7979	7979	
skills/legion-architect/references/acceptance-steps.md	748	748	
skills/legion-architect/references/acceptance.md	7994	7945	
skills/legion-architect/references/capped-pull-request.md	1365	1365	
skills/legion-architect/references/decomposition.md	7131	7131	
skills/legion-architect/references/design-gate.md	7445	7445	
skills/legion-architect/references/merge-window.md	1857	1857	
skills/legion-architect/references/operations.md	7160	7160	
skills/legion-architect/references/plan-changes.md	4130	4130	
skills/legion-architect/references/plan.md	7939	7939	
skills/legion-architect/references/release-refusals.md	1201	1201	
skills/legion-architect/references/surface-round.md	1687	1687	
skills/legion-architect/references/wake-routing-steps.md	1539	1539	
skills/legion-architect/references/wake-routing.md	4603	4212	
skills/legion-controller/SKILL.md	7378	7378	
skills/legion-controller/references/admission.md	5490	5490	
skills/legion-controller/references/backlog-stewardship.md	6599	6599	
skills/legion-controller/references/consolidation.md	3327	3327	
skills/legion-controller/references/daily-report.md	5674	5674	
skills/legion-controller/references/escalation.md	3854	3854	
skills/legion-controller/references/finding-asks-steps.md	2218	2218	
skills/legion-controller/references/finding-asks.md	7307	7307	
skills/legion-controller/references/held.md	3303	3303	
skills/legion-controller/references/operations-steps.md	7129	7129	
skills/legion-controller/references/operations.md	7847	7847	
skills/legion-controller/references/park-asks.md	7403	7403	
skills/legion-controller/references/parked-decisions.md	7969	7969	
skills/legion-controller/references/session.md	7993	7993	
skills/legion-controller/references/slack-mentions.md	4866	4866	
skills/legion-controller/references/triage.md	5793	5793	
skills/legion-controller/references/wakes.md	7919	7919	
skills/legion-controller/references/watched-workflows.md	4592	4592	
skills/legion-controller/references/weekly-audit.md	2578	2578	
skills/legion-controller/references/workspace-notices.md	680	680	
skills/legion-worker/SKILL.md	7969	7969	
skills/legion-worker/references/ci-checks.md	4618	4618	
skills/legion-worker/references/conflicts-and-rewrites-steps.md	1611	1611	
skills/legion-worker/references/conflicts-and-rewrites.md	6911	6911	
skills/legion-worker/references/findings-steps.md	2823	2823	
skills/legion-worker/references/findings.md	7504	7504	
skills/legion-worker/references/gh-and-credentials.md	1103	1103	
skills/legion-worker/references/github-reads.md	3330	3330	
skills/legion-worker/references/gvisor.md	1673	1673	
skills/legion-worker/references/merge-gate.md	7950	7950	
skills/legion-worker/references/next-change-with-no-pull-request.md	2551	2551	
skills/legion-worker/references/plan-tests.md	1794	1794	
skills/legion-worker/references/pr-body.md	5819	5819	
skills/legion-worker/references/repository-guides.md	7765	7765	
skills/legion-worker/references/results.md	6069	6069	
skills/legion-worker/references/review-threads.md	2664	2535	
skills/legion-worker/references/stop-rules.md	854	854	
skills/legion-worker/references/tools.md	7539	7539	
skills/legion-worker/references/withheld-capability.md	3118	3118	
```

Dispatch: INFRA-8378
Omp-Session: 01a26242-9b4d-71d0-bf2d-29a55fc773e9
