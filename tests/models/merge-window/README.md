# Merge-window model

This Quint model separates the rule for a merge-window verdict from the evaluator that posts it. A posted verdict can be stale. Safety is checked against **every current posted verdict**, not against a newly recomputed substitute. The accepted race deliberately ignores that observation boundary.

This is a design model, not a proof of the Go implementation. No property has a binding Go test in this change. Stacks, verdict replay against Go, and sequence conformance are separate changes. The shared models runner and its manifest file are not included here; the proposed manifest entry is at the end of this document.

## Files and tools

- `merge_window.qnt`: records, pure definitions, environment and system actions, properties, and fairness controls.
- `merge_window_test.qnt`: executable cases for rank, readiness, unread facts, shared heads, admission, group limits, and all modeled queue-exit causes.
- `race_bounds.qnt`: bounds **all** transitions, not just environment events, to check race minimality. Its terminal state stutters.
- `temporal_scenarios.qnt`: separate four-request fixtures for fairness and causal fault co-violations, not the unrestricted model check.
- `planted-faults/`: five patches, each changing only the evaluator's call. Definitions used by the properties do not change.
- `traces/accepted-race.itf.json`: a two-transition race in Informal Trace Format (ITF), including the simulator's action names and nondeterministic choices.

The measured tools are Quint **0.35.0**, Rust evaluator **v0.8.0**, and Quint's Veil backend with Lean **4.35.0**. No Java is needed or installed for these checks. The evaluator archive `quint_evaluator-x86_64-unknown-linux-gnu.tar.gz` was checked against SHA-256 `774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51` before it was placed in `QUINT_HOME/rust-evaluator-v0.8.0/`.

Install Quint into a private prefix, rather than changing a shared installation:

```sh
scratch=$(mktemp -d)
npm install --prefix "$scratch/quint" @informalsystems/quint@0.35.0
export PATH="$scratch/quint/node_modules/.bin:$PATH"
```

Veil's installation is owned by the shared toolchain (`quint veil install`). Its native state enumeration supports this model's records, maps, lists, sets, and parameterless fair actions. Its symbolic mode does **not** accept this model: it reports `an uncertified fold dependency exists is not supported`. Native bounded enumeration in `race_bounds.qnt` does not use that symbolic mode.

All commands below run from this directory. Use `--n-threads=1` on the simulator: the default used every visible processor on the measured host and was substantially slower for this model.

## State and definitions

`Facts.prs` has four numbered pull requests. `DeliveryRank` retains known/unread, issue presence, issue key, project, resolved priority, and the issue's own board rank. `compareRank` orders assigned priority first, uses board rank only within one project, treats equal priority across projects as equal, and puts an issue without priority above a request without an issue. The integer 5 represents an unassigned priority, not an additional assigned priority. The finite strings retain byte order, including `B` before `a`.

`ready` uses an approval at the current head or one carried through forward merges, provided no required check has failed. A queued request is ready without an approval. An old approval still makes a request a subject of the window; it does not make it ready as a holder. `admissible` is a separate abstraction of GitHub's admission: a subject with no failed required check and a passing posted head verdict can enter, including one with an old approval. Other GitHub admission requirements are assumed satisfied at that entry.

The directional conflict relation is over `(change head, protected head)`, relative to `Facts.base`. A push changes answers involving its new head, preserving answers for unchanged inputs. Reusing a head already present reuses its answers. A merge to main changes the base and can change all answers. The evaluator can see a rank, issue link, request state, or conflict answer as unread. An unread issue link differs from a successful read that found no issue. A failed read blocks only a judgment that needs that fact.

`judge` produces one member's kind, numbered holders, and unread facts. `evaluateHead` combines all subjects at the same head into one verdict. One failing member fails that head even if another member is free or queued. `state.posted` is keyed by head and retains both the verdict and the complete `Facts` used for it. All eight bounded heads, not just one selected request, are checked for current posted verdicts.

`pending`, `lost`, and stuttering represent coalesced events, lost events, and arbitrary delay. `evaluate` recomputes and posts; `reconcile` schedules another pass when facts and posts disagree, even after an event was lost. Computation and posting are one atomic model step. Overlapping passes, partial write failures, and reordered responses inside a pass are not modeled.

The external queue builds consecutive prefix groups in order, with independent group results and at most `BUILD_LIMIT` groups. A passed prefix can merge up to `MERGE_LIMIT` requests. A failed or timed-out group ejects its final request. Queue changes invalidate built groups and allow their prefixes to be rebuilt. A queue exit records both its members and its cause: landed, closed, group failed, group timed out, head pushed, or removed by a person. Evaluation's no-removal observation compares the queue before and after that firing step; it does not trust a persistent exit-cause label.

## Bounds and fairness

The unrestricted initial state has four open subjects, two initially ready, two projects, distinct heads, and a directional conflict relation. This is one explicitly chosen finite initial configuration, not enumeration of every possible initial configuration.

| State | Bound |
| --- | --- |
| Pull requests | 1, 2, 3, 4 |
| Assigned priorities | 0, 1; unassigned is encoded as 5 |
| Projects | `A`, `B` |
| Board ranks | `B`, `U`, `V`, `a` |
| Heads | 1 through 8; sharing a head is allowed |
| Main/base versions | Initial 0, at most five advances: one external advance and at most four nonempty queue merges |
| Required checks | One representative check, `ci-ok`; `merge-window` and optional checks do not count as failed required checks |
| Concurrent built groups / maximum merged prefix | 2 / 2 |
| Push; approval; dismissal; check result; rank change; issue-link change; close; reopen; failed read; person's removal; lost event; external main advance | Each at most once per behavior, across all requests |
| Passed group results | At most 64 per behavior, including groups invalidated before they merge |
| Failed / timed-out group results | At most one of each per behavior |
| All environment actions together | At most 78 per behavior, the sum of the per-kind bounds |

System actions do not spend the environment budget. Queue-result counters are separate from pushes and check results. A stutter is always available, including after all finite work is exhausted; termination of the bounded environment is not reported as a deadlock.

The temporal properties assume weak fairness of the parameterless actions directly listed by `step`:

- `evaluate`: a continuously pending pass eventually runs.
- `reconcile`: a continuously needed recovery pass eventually schedules evaluation.
- `enter1`, `enter2`, `enter3`, `enter4`: a continuously admissible request eventually enters.
- `build`, `resolveGroup`, `mergeGroup`, `ejectGroup`: continuously enabled queue work eventually happens. Fairness includes obtaining a group result, not only processing a result already received.

These assumptions permit arbitrary finite lag; there is no wall-clock deadline. Without the corresponding fairness, lag may be infinite. The environment bounds prevent perpetual pushes or readiness changes from being mistaken for a failure of the window's progress rule.

| Temporal property | Removed fairness in its negative control |
| --- | --- |
| `staleBecomesCurrent` | `staleWithoutEvaluator` removes `evaluate`; `staleWithoutReconcile` separately removes `reconcile` |
| `holderEventuallyReleased` | `holderWithoutEvaluator` removes `evaluate` |
| `readyReachesQueue` | `readyWithoutMerger` removes all four per-request entry actions |

`holderEventuallyReleased` is stated for held request 4 and holder 2. It requires a later posted verdict not naming 2 after 2 stops being ready; merges and closes stop readiness. `readyReachesQueue` checks each of the four requests and observes actual queue membership, not a history flag saying it entered once before.

## Properties and implementation boundary

All rows below are **design-only**: their binding Go test is **none** in this change. `TestVerdictAgreesWithTheModel` is the intended later binding for pure verdicts. `TestWindowSequenceAgreesWithTheModel` and `TestCapturedTraceIsAcceptedByTheModel` are the intended later bindings for action sequences and effects. Those tests are not supplied or claimed to pass here.

| Property and kind | Modeled observation | Production function or boundary | Assumptions |
| --- | --- | --- | --- |
| `entryRespectsCurrent` — hold | Sticky entry-time observation: a current passing posted verdict agrees with `evaluateHead` on current facts | `Evaluate`; the merger's reading of the head's check run | Recorded facts equal current facts; GitHub admission assumptions above |
| `holdersReady` — hold | Every named holder in every current post satisfies `ready` | `Ready`, `Evaluate` | Same complete facts and required-check set |
| `holdersHigher` — hold | Every named holder is strictly higher by `compareRank` | `CompareRank`, `Evaluate` | Resolved priority and own-project board order are the inputs |
| `holdersConflict` — hold | Every named holder has the directional conflict edge | `Needed`, `Evaluate`, conflict-worker answer boundary | Worker answers are correct for the base and heads |
| `highestNeverHeld` — hold | A ready request with no strictly higher ready request is not held in its current member verdict | `Ready`, `CompareRank`, `Evaluate` | Ties across projects are not strict precedence |
| `windowNeverDequeues` — hold | No evaluation step removes a queue member, whatever exit cause it records | Evaluator posting boundary; queue entry/exit handling | GitHub and a person's removals remain external actions |
| `staleBecomesCurrent` — hold, temporal | Current facts eventually have a matching posted snapshot | Evaluator and reconcile passes | Finite environment and stated fairness |
| `holderEventuallyReleased` — hold, temporal | A later posted member no longer names holder 2 | `Ready`, `Evaluate`, evaluator and reconcile passes | Finite environment and stated fairness, including queue results |
| `readyReachesQueue` — hold, temporal | A request that stays ready and admissible cannot stay outside the queue forever | Merger's entry boundary | Finite environment and stated fairness |
| `noRace` — violate | Entry is checked against current truth regardless of the posted snapshot | Gap between evaluator posting and merger entry | The accepted stale-post race is permitted |
| `neverEntered` — witness | An actual entry transition occurred | Merger's entry boundary | Same admission abstraction |
| `neverHeld` — witness | An evaluator posted a held member | `Evaluate`, posting pass | Same rank, readiness, and conflict definitions |
| `neverFreed` — witness | An evaluator ceased to name holders for a previously held member | `Evaluate`, posting pass | Same definitions and scheduled evaluation |
| `neverLanded` — witness | A queue transition marked a request landed | External GitHub merge queue | A group may pass and merge |

### Record coverage and gaps

The modeled package is `packages/envoy/internal/dispatch/mergewindow`. The named Go interfaces below are the intended binding contract, not a claim that this change supplies that package.

- `DeliveryRank`: all comparison inputs are present. `Priority *int` is represented by assigned values plus sentinel 5; string board ranks are restricted to the finite ordered alphabet above. Parent inheritance and database resolution are outside the model: the input is already resolved.
- `PullRequest`: number, head, facts/checks head, head/base refs, draft, queue membership, approval commits, carried approvals, failed checks, stack membership/knowledge, rank, and unread facts are present. Reviewer identities and multiple equivalent approvals are projected to a set of approved commits. Required-check names are projected to one representative failure bit. Pending and completed-success results are indistinguishable to `Ready`; non-window requirements are assumed satisfied at queue admission. Stack membership is fixed to known/no stack in this change.
- `Snapshot`: one repository and default branch `main` are fixed. Base SHA is a symbolic version, pull requests are the map above, and merge groups are explicit external queue state. Whole-repository GitHub-read age/outage, the actual required-check configuration, and repository discovery are not modeled.
- `ConflictKey` / `Answers`: base and directional head pairs are represented; `Below` is empty without stacks. Answers come from a finite catalog: initial directional edges, no edges, or all edges. A pushed new head changes only its incident edges. Computing these answers with Git, squash construction, conflicts with main, worker method versions, caches, and transport are gaps; the conflict worker's own tests must cover them.
- `PullRequestVerdict` / `Holder`: kind, request number, holder numbers, and unread reasons are represented. Layer numbers require stacks. File lists and rendered lines are not modeled.
- `HeadVerdict`: aggregation and passing/failing conclusion are modeled. `ConflictsWithBase` and `MergeGroup` success verdicts, titles, summaries, truncation, and GitHub check-run identifiers are gaps. A shared head retains separate member numbers and can fail while one member is queued.
- `Needed`: relevant pairs are read from the abstract answer relation. Worker-query batching and evaluation order are not checked against the Go query planner.
- Events: delay, loss, and recovery are modeled, not delivery guarantees of the real transport. Event payload normalization, stale cached input snapshots, write rate limits, webhook authentication, and exact schedules are gaps.
- GitHub group results are chosen freely, not proved from CI execution. Batch timers, minimum group sizes, rebuilding optimizations, actual Git trees, GitHub's removal of a request that ceases to meet another requirement, and the special merge-group check run are gaps. The no-dequeue property proves only absence of a direct window removal, not absence of a removal performed by GitHub.
- Every connection to production is a gap until its Go binding test exists. Passing model checks do not prove that the evaluator runs, that the reconcile timer fires, or that the GitHub adapter refrains from a dequeue call.

## Interface to a larger system model

Consumed observations are issue identity and resolved rank, pull-request identity and head, approval/check facts at heads, conflict answers at a base, and queue events. An approval can be at an older head; head-scoped facts can be unread; pending events can be delayed, lost, or recovered. Environment actions may occur in any enabled order. Cached input snapshots and overlapping/reordered posting passes are outside this atomic evaluator boundary.

Emitted observations are one posted verdict per head, with each member's number, kind, holders and unread reasons. The merger can enter a request on a passing **posted** verdict before it is recomputed. The window emits no removal. GitHub emits group creation, group results, and queue exits with causes. Under weak fairness, lag is finite but unbounded in steps; without it, the model permits indefinite lag.

The shared identities with a workflow model are the issue key, pull-request number, and pull-request head. A system projection retains `state.facts.prs[n].rank.issueKey`, `state.facts.prs[n].head`, queue membership, and `state.posted[head]` including its member-number map and observed facts. It must not replace the head-keyed map with one verdict per request, discard unread-vs-absent, or reinterpret a stale pass as a current judgment. `entered`, `wasHeld`, `freed`, `landed`, and the sticky safety flags are test observations, not emitted production fields. The enclosing system model is not defined here.

## Commands and measured results

The simulator checks sampled finite traces, not all reachable states and not temporal properties. Its fixed workload is seed 6540, 10,000 samples, at most 30 transitions, and one worker:

```sh
quint test merge_window_test.qnt --seed=6540
quint run merge_window.qnt --backend=rust --n-threads=1 --seed=6540 \
  --max-samples=10000 --max-steps=30 \
  --invariants entryRespectsCurrent holdersReady holdersHigher holdersConflict highestNeverHeld windowNeverDequeues
```

For each witness, run the same simulator command with `--invariant=NAME --mbt --out-itf=NAME.itf.json` instead of `--invariants ...`. An expected violation has exit 1, must name that property, and must produce a trace; a parser/backend error is not a witness. The race uses `NAME=noRace` and `--max-steps=2`. The four witnesses and race were obtained before the final safety run.

The definition controls run `quint test merge_window_test.qnt --seed=6540 --match=rankTest` after making cross-project board ranks comparable, or `--match=readinessTest` after each of three separate mutations: accepting an approval at any head, ignoring failed required checks, or ignoring queued readiness. Each mutation made an assertion fail; the unchanged module subsequently passed all 17 tests.

| Check | Tool and result | Elapsed seconds |
| --- | --- | --- |
| All definition and queue tests | Quint test: 17 passing | 4.282 |
| `quint typecheck merge_window_test.qnt` | Typecheck passes, including the imported main model | 2.344 |
| `quint typecheck race_bounds.qnt` | Typecheck passes | 2.178 |
| `quint typecheck temporal_scenarios.qnt` | Typecheck passes, including the fault diagnostic fixtures | 2.149 |
| Cross-project rank comparison control | Test fails with `Assertion failed` | 2.367 |
| Old-head approval readiness control | Test fails with `Assertion failed` | 2.331 |
| Failed required check readiness control | Test fails with `Assertion failed` | 2.151 |
| Queued-without-approval readiness control | Test fails with `Assertion failed` | 3.242 |
| Six safety properties, full `step`, 10,000 sampled traces | Rust simulator: no violation | 50.215 |
| `neverEntered` | Rust simulator: named violation and ITF | 2.183 |
| `neverHeld` | Rust simulator: named violation and ITF | 2.015 |
| `neverFreed` | Rust simulator: named violation and ITF | 2.015 |
| `neverLanded` | Rust simulator: named violation and ITF | 2.054 |
| `noRace`, depth 2 | Rust simulator: named violation and two-transition ITF | 1.951 |
| `noRace`, depth at most 1 | Native Veil enumeration: no violation | 43.856 |
| `noRace`, depth at most 2 | Native Veil enumeration: counterexample | 40.216 |
| Symbolic Veil race search | Gap: unsupported uncertified `exists` fold; no result was accepted | 6.94 |
| Full reachable-state safety enumeration, without a depth bound | Gap: preliminary run exceeded 300 seconds; no exhaustive full-model safety result | 300 limit |
| Temporal check using `init` with a close/lost-only action slice | Gap: exceeded 600 seconds; this is not a passing temporal result | 600.207 |

The native race commands are:

```sh
quint verify race_bounds.qnt --backend=veil --init=boundedInit --step=depthOne --invariant=noRace
quint verify race_bounds.qnt --backend=veil --init=boundedInit --step=depthTwo --invariant=noRace --out-itf=race.itf.json
```

The first command includes the initial state and all paths of length one. The second admits a race in two transitions. Together with the recorded two-transition simulator trace this establishes minimality without assuming that Veil returns a shortest trace on an unrestricted search. In that trace request 1 enters and becomes ready by queue membership; request 2 then enters on its old pass before evaluation can post its new hold. `raceEntry` becomes true while `badEntry` stays false: no current-post safety property was replaced to accommodate the race.

### Temporal diagnostics and controls

The diagnostic fixture keeps four requests and the same pure definitions, posted snapshots, system actions, queue limits, counters and fairness. Requests 1, 3 and 4 start with a failed required check, so only 2 can enter. The available environment actions are closing 2 and losing an event. This distinct initial state and restricted environment make the diagnostic cheaper; **its results do not establish the temporal properties of the unrestricted model**.

Use `quint verify temporal_scenarios.qnt --backend=veil --init=scenarioInit --step=scenarioStep --temporal=PROPERTY`. For the positive diagnostic, `PROPERTY` is the comma-separated list `staleBecomesCurrent,holderEventuallyReleased,readyReachesQueue`. The negative controls use the four property names in the fairness-control table individually. A negative result is accepted only with a lasso counterexample, not merely exit 1.

| Diagnostic property | Native Veil result | Elapsed seconds |
| --- | --- | --- |
| All three temporal properties with fairness | Hold in this fixture; 3,474 product states | 98.334 |
| `staleWithoutEvaluator` | Lasso counterexample | 58.886 |
| `staleWithoutReconcile` | Lasso counterexample | 57.075 |
| `holderWithoutEvaluator` | Lasso counterexample | 65.072 |
| `readyWithoutMerger` | Lasso counterexample | 65.553 |

The unrestricted command remains `quint verify merge_window.qnt --backend=veil --temporal=staleBecomesCurrent,holderEventuallyReleased,readyReachesQueue`. A result for the smaller diagnostic is not a substitute for that check in the shared runner.

Two further fixtures isolate fault consequences without changing a pure definition or a fairness assumption. `scenarioInit` with `failedHolderStep` fails request 2's required check while retaining its approval. `queueOnlyInit` with `queueOnlyStep` starts request 2 queued with an old approval, and also permits request 3 to enter. Both still have four requests and the same queue limits. Run the same temporal command with the corresponding `--init`, `--step`, and properties below.

| Unmutated diagnostic | Properties | Native Veil result | Elapsed seconds |
| --- | --- | --- | --- |
| `scenarioInit`, `failedHolderStep` | `holderEventuallyReleased` | Holds; 581 product states | 67.569 |
| `queueOnlyInit`, `queueOnlyStep` | `holderEventuallyReleased,staleBecomesCurrent` | Hold; 30,650 product states | 124.116 |

## Planted faults

Apply one patch to a private copy of this directory with `patch --fuzz=0 -p1 < planted-faults/NAME.patch`. All five patches were checked with zero fuzz. Do not patch a property definition.

For the four safety faults, use the fixed simulator workload above and their named property. For `own-push-only`, use the temporal diagnostic command for `staleBecomesCurrent` in the patched copy. A failure must be a named invariant violation or an actual temporal counterexample, never an unrelated CLI error.

| Patch | Required violation | Observed named result | Elapsed seconds |
| --- | --- | --- | --- |
| `own-push-only.patch` | `staleBecomesCurrent` | Native Veil lasso counterexample in the diagnostic fixture | 58.359 |
| `approval-only.patch` | `holdersReady` | Named violation, ITF | 2.066 |
| `window-dequeues.patch` | `windowNeverDequeues` | Named violation, ITF | 1.859 |
| `unread-as-none.patch` | `entryRespectsCurrent` | Named violation, ITF | 2.120 |
| `ignore-conflicts.patch` | `holdersConflict` | Named violation, ITF | 2.010 |

Every patch must violate its required property. Its expectation may also list a hold property that fails for the same reason, with that reason stated. Any unlisted hold-property violation, deadlock, or tool error fails the fault run. The manifest retains the required property separately from these permitted co-violations; an additional failure never substitutes for the required one. Race and witness searches retain their separate expected violations.

The approval-only fault also violates `highestNeverHeld`: a non-ready approved request can incorrectly hold the highest-ranked ready request. The unread-as-none fault also violates `holdersHigher` and `highestNeverHeld`: treating an unread link as absent can invent strict precedence and thereby hold a ready request that has no truly higher ready request. All three additional safety failures were observed separately. The definitions of these properties are unchanged.

| Patch | Additional safety violation | Rust simulator result | Elapsed seconds |
| --- | --- | --- | --- |
| `approval-only.patch` | `highestNeverHeld` | Named violation, ITF | 3.396 |
| `unread-as-none.patch` | `holdersHigher` | Named violation, ITF | 2.440 |
| `unread-as-none.patch` | `highestNeverHeld` | Named violation, ITF | 4.893 |

The own-push-only fault also prevents release of an obsolete holder because the required reevaluation never posts. The approval-only fault can continue naming a holder after its required check fails while its approval remains. Native Veil found lasso counterexamples for `holderEventuallyReleased` under `scenarioInit`/`scenarioStep` for own-push-only (67.052 seconds) and `scenarioInit`/`failedHolderStep` for approval-only (68.406 seconds).

The dequeue fault also violates `holderEventuallyReleased`: repeatedly removing and readmitting a queue-only-ready holder can retain its held verdict forever. It can violate `staleBecomesCurrent` too: with two entrants, alternating the queued subsets at evaluation keeps every recorded snapshot stale.

| Dequeue fault's additional temporal property | Complete native Veil result | Quint CLI result | Elapsed seconds |
| --- | --- | --- | --- |
| `holderEventuallyReleased` | Lasso counterexample; 746 stem states, 9 loop states | Error: reported no result | 10.916 |
| `staleBecomesCurrent` | Lasso counterexample; 813 stem states, 6 loop states | Error: reported no result | 78.184 |

These two runs use `queueOnlyInit`/`queueOnlyStep` and `--verbosity=4`. The native checker's complete JSON was captured to a regular file and decoded, requiring `found_violation`, `liveness_failure`, the named property, and a nonempty lasso. The CLI qualification is still a gap, not a pass. Quint's Veil collector truncates a long multiline result before parsing it; its ordinary holder diagnostic failed with that unrelated error in 70.476 seconds. Verbose output to a pipe was also truncated before process exit. No tool code was changed, and neither error was accepted as a violation. The shared runner must qualify or fix this output path before claiming these CLI checks pass.

After excluding each fault's listed safety violations, the remaining safety properties were sampled separately at seed 6540, 10,000 traces and 30 transitions. Each command uses the fixed Rust workload above and `--invariants` followed by the listed remaining names. This sampling is not a proof that the faults have no other effects in the full model.

| Fault | Remaining safety properties | Rust simulator result | Elapsed seconds |
| --- | --- | --- | --- |
| `own-push-only` | All six | No violation | 31.261 |
| `approval-only` | `entryRespectsCurrent`, `holdersHigher`, `holdersConflict`, `windowNeverDequeues` | No violation | 35.111 |
| `window-dequeues` | `entryRespectsCurrent`, `holdersReady`, `holdersHigher`, `holdersConflict`, `highestNeverHeld` | No violation | 47.462 |
| `unread-as-none` | `holdersReady`, `holdersConflict`, `windowNeverDequeues` | No violation | 35.238 |
| `ignore-conflicts` | `entryRespectsCurrent`, `holdersReady`, `holdersHigher`, `highestNeverHeld`, `windowNeverDequeues` | No violation | 45.203 |

## Proposed shared-manifest entry

This block contains the shared contract's directory, production paths, bounds, property kinds, and five required fault/property pairs. It is data for the shared pipeline's eventual manifest format, not an installed runner or a claim that `models-check` exists.

```json
{
  "name": "merge-window",
  "directory": "tests/models/merge-window",
  "model": "merge_window.qnt",
  "init": "init",
  "step": "step",
  "code_paths": ["packages/envoy/internal/dispatch/mergewindow"],
  "bounds": {
    "pull_requests": 4,
    "priorities": [0, 1],
    "unassigned_priority_encoding": 5,
    "projects": ["A", "B"],
    "board_ranks": ["B", "U", "V", "a"],
    "heads": [1, 2, 3, 4, 5, 6, 7, 8],
    "queue_build_limit": 2,
    "queue_merge_limit": 2,
    "environment_total": 78,
    "environment_per_kind": {
      "push": 1, "approve": 1, "dismiss": 1, "checks": 1,
      "rank": 1, "issue": 1, "close": 1, "reopen": 1,
      "unread": 1, "person": 1, "lost": 1, "main": 1,
      "group-passed": 64, "group-failed": 1, "group-timed-out": 1
    }
  },
  "properties": [
    {"name": "entryRespectsCurrent", "kind": "hold", "check": "invariant"},
    {"name": "holdersReady", "kind": "hold", "check": "invariant"},
    {"name": "holdersHigher", "kind": "hold", "check": "invariant"},
    {"name": "holdersConflict", "kind": "hold", "check": "invariant"},
    {"name": "highestNeverHeld", "kind": "hold", "check": "invariant"},
    {"name": "windowNeverDequeues", "kind": "hold", "check": "invariant"},
    {"name": "staleBecomesCurrent", "kind": "hold", "check": "temporal"},
    {"name": "holderEventuallyReleased", "kind": "hold", "check": "temporal"},
    {"name": "readyReachesQueue", "kind": "hold", "check": "temporal"},
    {"name": "noRace", "kind": "violate", "check": "invariant"},
    {"name": "neverEntered", "kind": "witness", "check": "invariant"},
    {"name": "neverHeld", "kind": "witness", "check": "invariant"},
    {"name": "neverFreed", "kind": "witness", "check": "invariant"},
    {"name": "neverLanded", "kind": "witness", "check": "invariant"}
  ],
  "planted_faults": [
    {"patch": "planted-faults/own-push-only.patch", "must_violate": "staleBecomesCurrent", "may_also_violate": [
      {"name": "holderEventuallyReleased", "reason": "Skipping reevaluation also leaves an obsolete holder in the posted verdict."}
    ]},
    {"patch": "planted-faults/approval-only.patch", "must_violate": "holdersReady", "may_also_violate": [
      {"name": "highestNeverHeld", "reason": "A non-ready approved request can hold the highest-ranked ready request."},
      {"name": "holderEventuallyReleased", "reason": "An approval can remain after a failed required check, so the faulty evaluator keeps naming that holder."}
    ]},
    {"patch": "planted-faults/window-dequeues.patch", "must_violate": "windowNeverDequeues", "may_also_violate": [
      {"name": "holderEventuallyReleased", "reason": "Repeated dequeue and readmission of a queue-only-ready holder can retain its held verdict forever."},
      {"name": "staleBecomesCurrent", "reason": "Alternating queued subsets at evaluation can keep all posted snapshots stale."}
    ]},
    {"patch": "planted-faults/unread-as-none.patch", "must_violate": "entryRespectsCurrent", "may_also_violate": [
      {"name": "holdersHigher", "reason": "Treating an unread issue link as absent can invent strict precedence."},
      {"name": "highestNeverHeld", "reason": "The invented precedence can hold a ready request that has no higher ready request."}
    ]},
    {"patch": "planted-faults/ignore-conflicts.patch", "must_violate": "holdersConflict"}
  ]
}
```
