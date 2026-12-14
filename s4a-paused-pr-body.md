## For the reviewer

**Status:** Draft. This slice is paused while the lock-removal milestone is finished. It is not ready for review or merge.

**Outcome:** Daemon code can request compaction or a fresh session without making an HTTP request. The existing HTTP routes keep their responses and decisions.

**Issue and slice:** INFRA-8378, slice S4a of `local://plan-INFRA-8378.md`. This is the behavior-neutral refactor that precedes the automated recovery slice.

**Before and after:** The API package exposed zero recovery operations to non-HTTP callers; it now exposes two, `Recoveries.Compact` and `Recoveries.FreshSession`. The two HTTP routes, their status codes and response shapes do not change. `git diff --stat abc7d87c` reports 15 files, +1,048/−1,223 lines.

## Design

`Recoveries` uses the claim store, supervisor and route decisions supplied at construction. Construction refuses nil route decisions, so a daemon caller must use the same decision set as its HTTP server. The HTTP routes wrap their existing server. The effects return a response, and a `Refusal` when the operation cannot run. `FreshSession` also reports whether a process was started.

The working plan sketched a `Refusal` containing only status, code and message. Its route adapter now retains the structured pause response, the sentence-only missing-claim refusal, and fresh-session's caller-contract shaping and three-valued outcome. This preserves existing observable distinctions rather than changing them to fit the sketch.

No API contract entry or daemon API version bump is added: the HTTP/JSON contract is unchanged. No changelog fragment is added for this internal refactor. The existing test helpers were moved to the effect boundary; the new route comparisons exercise the HTTP adapter, including the three distinctions above.

## Verification

- The API package passed with `-race` against PostgreSQL and in-process NATS at the original base (`daemon-go-x7qv6`) and on the integration-base tree before the constructor change (`daemon-go-zw5nb`). The final suite did not finish before the pause.
- The effect/route comparison and seven named contract and caller checks passed with `-race` (`daemon-go-9nm4p`). After requiring shared decisions, seven targeted checks passed (`daemon-go-zlpws`), including the route and effect holding the supplied decision set.
- Build, vet and golangci-lint v2.15.0 passed on the integration-base tree before the constructor change (`daemon-go-p6hf2`). Final tool checks and Gazelle did not finish before the pause.
- On the earlier effect tree, changing the missing-claim code and clearing `AfterStop` made their two comparison cases fail while successful compaction passed (`daemon-go-wp9wb`). Removing the structured pause payload made the paused-project case fail while successful compaction passed (`daemon-go-jmnz6`). Returning `started=false` when a restarted phase task waits for a slot failed both relevant cases while the waiting-for-admission control passed (`daemon-go-mb25q`). The final shared-decision mutation did not finish before the pause.

## Scope and rollout

All changed production files are in `packages/daemon/internal/api`; no prompt or skill text changes in this behavior-neutral slice. The new Go operations have no production caller yet; the following slice will call them. The HTTP routes continue to use the same server and decisions, and no migration or compatibility shim is introduced.

The additional test files `harness_test.go`, `compact_test.go` and `pause_test.go` give the route and effect the same decision set. They are outside the working plan's named file list; the shared-decision constructor requires them.

## Hardening ledger

- The new BUILD entries were edited by hand. The first Gazelle run found only its temporary driver. The corrected run did not finish before the pause.
- A draft empty API-contract entry was removed: the route contract did not change, so it must not move the daemon API version.

## Changed interfaces

Search: `git grep -n 'NewRecoveries(\|\.Compact(\|\.FreshSession(' -- packages/daemon/internal`.

- `api.Recoveries.Compact` and `FreshSession` are new package APIs. The routes and the effect share the same server decisions; the following slice is their first daemon caller. They ship in the same Go module, with no shim.
- `Refusal` is a Go value, not a new wire shape. The HTTP adapter retains the existing status, sentence-only refusal and structured pause fields.

## Prompt and skill size

`python3 size-check.py --repo . --base abc7d87cc9895afeb52951022a883f3075caaa26 --head ec78feef6d44af6c8ead26b7d1dc688f9d3ef949 --size-only`

S4a changes no prompt or skill text and has no named passage in the slice's size table. The check rejects a larger or new protected file. Its control also detects a named passage moved to another protected file; the planted larger, new and moved cases each failed. The retro skill is unchanged.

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
packages/daemon/internal/prompts/go/architect-common.md	91024	91024	
packages/daemon/internal/prompts/go/architect-root.md	14488	14488	
packages/daemon/internal/prompts/go/architect.md	4022	4022	
packages/daemon/internal/prompts/go/claude-mechanics.md	2565	2565	
packages/daemon/internal/prompts/go/controller-headless.md	2801	2801	
packages/daemon/internal/prompts/go/controller-interactive.md	1002	1002	
packages/daemon/internal/prompts/go/implementer.md	9236	9236	
packages/daemon/internal/prompts/go/merger.md	4802	4802	
packages/daemon/internal/prompts/go/planner.md	597	597	
packages/daemon/internal/prompts/go/reviewer.md	12615	12615	
packages/daemon/internal/prompts/go/sub-owner.md	2448	2448	
packages/daemon/internal/prompts/go/tester.md	6944	6944	
packages/daemon/internal/prompts/go/worker-common.md	39211	39211	
packages/daemon/internal/prompts/prompts.go	11260	11260	
packages/daemon/internal/prompts/prompts_test.go	12244	12244	
packages/daemon/internal/prompts/roles/architect-root.md	26441	26441	
packages/daemon/internal/prompts/roles/architect.md	23079	23079	
packages/daemon/internal/prompts/roles/controller-root.md	5711	5711	
packages/daemon/internal/prompts/roles/core/common.md	2888	2888	
packages/daemon/internal/prompts/roles/core/implementer.md	7473	7473	
packages/daemon/internal/prompts/roles/core/oracle.md	771	771	
packages/daemon/internal/prompts/roles/core/planner.md	5719	5719	
packages/daemon/internal/prompts/roles/core/reviewer.md	8255	8255	
packages/daemon/internal/prompts/roles/core/tester.md	8316	8316	
packages/daemon/internal/prompts/roles/implementer.md	15110	15110	
packages/daemon/internal/prompts/roles/mechanics/headless.md	16401	16401	
packages/daemon/internal/prompts/roles/mechanics/interactive.md	1834	1834	
packages/daemon/internal/prompts/roles/merger.md	40399	40399	
packages/daemon/internal/prompts/roles/planner.md	11169	11169	
packages/daemon/internal/prompts/roles/reviewer.md	18017	18017	
packages/daemon/internal/prompts/roles/tester.md	12501	12501	
packages/daemon/internal/prompts/roles_test.go	3061	3061	
skills/legion-architect/SKILL.md	7979	7979	
skills/legion-architect/references/acceptance-steps.md	748	748	
skills/legion-architect/references/acceptance.md	7994	7994	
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
skills/legion-architect/references/wake-routing.md	4603	4603	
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
skills/legion-worker/references/review-threads.md	2664	2664	
skills/legion-worker/references/stop-rules.md	854	854	
skills/legion-worker/references/tools.md	7539	7539	
skills/legion-worker/references/withheld-capability.md	3118	3118	
```

Dispatch: INFRA-8378
Omp-Session: 01a26242-9b4d-71d0-bf2d-29a55fc773e9
