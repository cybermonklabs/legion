# Merge-window model

**Owner:** repository maintainers.

This Quint model separates the verdict rule from the evaluator that posts it.
The evaluator uses Dispatch's recorded facts, which can miss a lost GitHub event, so a posted verdict can be stale.
A verdict is current when its recorded facts equal the window's current inputs.
Verdict-safety checks use that observation boundary.
Queue-removal safety instead checks queue transitions independently of the posted verdict.
The race check ignores posted-verdict freshness.

The modeled production package is `packages/envoy/internal/dispatch/mergewindow`.
The pure verdict is `Evaluate(Snapshot, Answers)` in `window.go`, and `mergewindowtest/harness.go` is the runtime harness.
This is a design model, not an exhaustive proof of the Go implementation.
The native schedule registers seven Go comparisons in `model_replay_test.go`, `model_sequence_test.go`, `model_captail_test.go` and `model_carry_test.go`:
`TestVerdictAgreesWithTheModel`, `TestWindowSequenceAgreesWithTheModel`, `TestCapturedTraceIsAcceptedByTheModel`, `TestConflictOnlySampleTakesEveryNonOrderEvent`, `TestStackJoinAgreesWithTheModel`, `TestWindowCapTailAndNeverReadAgreeWithTheModel` and `TestWindowCarryAgreesWithTheModel`.
These tests check selected executions, not every Go execution.
Known rank failures are counted separately from agreements.
The scoped replay results do not claim full conformance ("Trace contract for the Go replays").

The model has no explicit merge-order relation. "B after A" uses only `blocked_by` and stacks.
The removal of that relation includes its facts, actions, inheritance, properties, faults, replay and census rows.
Every retained check keeps its selectors, bounds, samples, seeds, heaps, timeouts and fairness.

The rule covers delivery rank, readiness, conflict answers, shared heads, native stacks (the window's spec, R7), the queue rule R25: an entry already in the merge queue holds, at any rank and for its stay, a request whose head conflicts with it ("Entries already in the merge queue"), and the window's spec at version 35: a queue cap for each repository with entry under it by effective rank (R26), the one removal of the queue's tail when the cap first applies (R4), and the give-way success after the read gap (R8) ("The queue cap and the read gap"). Delivery rank and readiness follow the window's spec at version 41, as this model's spec at version 34 states them in its R2: R1 and R19's one rule, the issue's own board rank in one order across projects with an unfinished `blocked_by` prerequisite ranked at least as high as each unfinished issue it blocks, and R2's readiness, every required check passed at the head ("State and definitions").

Comments with `plan-window:N` retain historical line references.
The semantic rules, bounds, fairness assumptions and implementation gaps are stated in this document without requiring those external records.

Execution uses the checker-native steps in `.github/ci/model-checks.yaml`, called by `.github/workflows/ci-job-models.yaml` and build Jobs.
The complete effective schedule is [native-checks.md](native-checks.md), including every old property, fault observation, baseline and resource.
References below to manifest labels or selector objects identify the immutable inventory at `7a5900ba2aaa9948614aa5a87c5716f77db4e2f0`.
That inventory is historical source evidence, not a retained runtime manifest.

## Files

- `merge_window.qnt`: records, pure definitions, environment and system actions, properties and fairness controls, over two constants: the instance's requests `PRS` and heads `HEADS`. Its `step` is the full model's step and its `init` the full model's start, which `merge_window_full`, `merge_window_deep` and `race_bounds` take. The step includes the queue cap's setting (`configureCap`), the read gap (`readGap`), the tail removal (`removeTail`) and the change of an issue's `blocked_by` facts (`changeBlocking`). Every other module instantiates this one.
- `merge_window_checks.qnt`: two modules, on requests 1 to 4 and heads 1 to 8.
  - `merge_window_full` is the full model with a transition counter. The simulator samples it.
  - `merge_window_checks` is TLC's module of sixteen fixtures: fixed starting states chosen at init, each with its own environment action. `cap-optional` adds a configured full optional queue and both required-check transitions; `base-conflict` and `resolved-merge` exercise readiness. `stackInit` retains its four stack fixtures (`stack-run`, `stack-rank`, `stack-unready`, `shared-layer`), and `capGapInit` retains its four cap/read-gap fixtures (`cap-full`, `cap-rank`, `give-way`, `cap-tail`). The `ci` depth samples `init`; existing deep fixture rows retain their selectors and bounds.
    It also declares the aliases that the manifest's fixture rows name: `<p>OnFixtures` from `init`, `<p>OnStacks` from `stackInit` and `<p>OnCapGap` from `capGapInit` ("Every original check and where it runs").
  - Each module names the properties of `merge_window.qnt`, so both tools check one text, and each adds the race's two length bounds.
- `merge_window_deep.qnt`, module `merge_window_deep`: the full environment on requests 1, 2 and 4 and heads 1 to 6, with GitHub's merge queue taken by its effects ("The deep module"). TLC checks it at the `deep` depth. It names every property and adds the race's length bounds. It also holds the bounded steps `stepWithin(K)`, the step's seven parts (the tail removal the seventh), and the two inductive invariants with their Apalache starts.
  It also declares the aliases that the manifest's `deep` rows of this module name: the full environment, `stepWithin1` to `stepWithin4`, and the Apalache rows with their two start controls ("Every original check and where it runs").
- `merge_window_fast.qnt`: the fast check's temporal instances ("The fast check at `ci`"), two modules, each on the requests and heads its scenarios need, with a deterministic environment: `merge_window_fast_holder` (requests 2 and 4, the `failed-holder` scenario) and `merge_window_fast_top` (requests 2 to 4, the three deadlock scenarios). Every depth checks the temporal properties and their faults on them. Each module's `init` assigns its start as a literal of `merge_window_fast_starts.qnt` ("Literal starts").
- `merge_window_fast_starts.qnt`: the four starts of the fast instances, each the value of `W::startState(<facts>, List())` for a fast scenario's facts, written as data. `generate_fast_starts.py` writes it; it is never edited by hand ("Literal starts").
- `merge_window_fast_test.qnt`: four declared `quint test` cases, one for each literal start, each asserting that the literal equals the start it stands for ("Literal starts").
- `merge_window_deep_test.qnt`: `quint test` cases for the two candidate inductive invariants of `merge_window_deep`, on concrete states of the deep instance: reachable states each candidate must keep and unreachable states that broke a proof, which it must refuse ("Induction predicate and finite carriers"). They prove nothing about induction.
- `generate_fast_starts.py`: writes `merge_window_fast_starts.qnt` from `merge_window.qnt` and `merge_window_fast.qnt` with the pinned Quint ("Literal starts").
- `merge_window_test.qnt`: `quint test` cases covering rank (board rank, then creation time, then key; priority ignored; the `blocked_by` rule) and the Go replays' rank control, readiness (a required check running or missing, checks read only at an older head, base conflicts and conflict-resolving merges included), unread and stale facts, shared heads, native stacks, entries already in the queue, queue reads, the queue cap (its order of entry by effective rank, then own rank, included) and its tail removal, and the read gap. A case count is not a result: each revision needs its own run.
  Its separate `merge_window_five_test` module contains `tiedTopsWithDifferentRunRanksTest`, the five-request regression for the reconstructed tied-top finding.
  The native `five-request-tests` steps run it in the existing `ci` and `deep` parts for `merge_window_test.qnt`, after the original module.
- `race_bounds.qnt`: bounds **all** transitions of the full model, for the race's minimality and a bounded exhaustive check of the safety properties. Its terminal state stutters.
  The manifest checks it from `boundedInit` with `depthOne`, `depthTwo` and `depthThree`, through the aliases it declares ("Every original check and where it runs").
- `temporal_scenarios.qnt`: two four-request fixtures for the temporal co-violations of the approval-only and window-dequeues faults.
  The manifest checks the temporal properties on each fixture, from its own init and step, through the aliases it declares.
- `faults/`: 22 physical model patches and 13 `code-*.patch` files of the window's production code.
  Every patch has native coverage.
  `cap-while-optional` forces cap enforcement on an optional check and must violate `capApplicability` after a full passing baseline at both depths.
  The carry comparison retains both code faults and their complete baselines.
- `controls/`: the eighteen definition controls, each a patch of one definition of `merge_window.qnt`, and two manual production controls of the Go replays' allowance of known rank failures ("Definition controls").
- `traces/accepted-race.itf.json`: the canonical two-transition lost-enqueue trace in Informal Trace Format (ITF), with `merge_window_full::W::state` and `transitions`. `traces/accepted-race-original.itf.json` preserves the historical JSON values, source metadata, `enterAny` actions and choices as an archival control; only its whitespace follows the repository formatter. It is not a replay input of the current schema.
- The replay-only `rankControl` metadata records the model's own verdicts under the historical comparator (`CODE_RANK`) and the three rules between it and the model's (`rankControlAt`). `model_rank_replay_test.go` checks the real comparator against actual model and `Needed`/`Evaluate` results, including unrelated member, head, queue and Dispatch-record errors beside a historical rank failure, and closes the known-failure allowance when `rankProbe` finds the canonical creation/key order (`TestKnownRankFailuresCloseOnTheOneRank`).

The pinned tools are Quint **0.35.0**, its Rust evaluator **0.8.0**, and TLC from the pinned Apalache distribution.
`.github/actions/install-model-tools/install.sh` installs them from `.github/ci-tools.yaml` with digest checks.
The [shared execution guide](../README.md#run-a-model) gives the install procedure.

## Run the model

Run each native step from the repository root with the environment shown in the workflow.
The [complete command map](native-checks.md) gives every literal command, selector, resource and required baseline.
The fast surface is the `model-merge-window` caller of `.github/workflows/ci-job-models.yaml`.
Its 44 matrix legs each have a five-minute deadline, including setup and compilation, and each leg's check run is `model-merge-window / model-merge-window (<part>)`.
One leg runs the placement control, which refuses the model when its directory, README, affected-code Bazel target, a bound, a property step or a planted fault step is missing.
Every planted fast fault, witness and Go comparison remains required.
A Go comparison reads the target's results from its own Bazel invocation's Build Event Protocol file, and a leg's baseline and faults share that leg's own trace directory.
No passing fast time is claimed before the parent measures that surface.

Deep GitHub legs retain full-environment sampling.
The standalone `.github/workflows/formal-models-deep-jobs.yaml` submits the 85 exhaustive rows using the same native step commands.
It retains each row's heap, eight workers, cumulative bound, induction components, observations and checkpoint continuation.
Run Java only in CI or a build Job.
A timeout, incomplete proof or missing baseline is `could_not_run`, never a pass.

The affected-code carriers are the jobs' `BAZEL_TARGETS` variables in `.github/workflows/ci-job-models.yaml` and two `job_steps_test` data lists in `.github/ci/jobs/BUILD.bazel`.
The `model-merge-window` job's `BAZEL_TARGETS` to `BAZEL_TARGETS_7` each name `//packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test` and `//.github/ci/jobs:model-merge-window_steps`.
The `formal-models-deep` job's `BAZEL_TARGETS` names `//.github/ci/jobs:formal-models-deep_steps`, and its `BAZEL_TARGETS_2` to `BAZEL_TARGETS_8` each name `mergewindow_model_test` and that target.
The data lists of `model-merge-window_steps` and `formal-models-deep_steps` each hold `//packages/envoy/internal/dispatch/mergewindow:tree`, `//packages/envoy/internal/dispatch/deliveryrank:tree`, `//packages/envoy/internal/dispatch/delivery:window_reconcile.go`, the file `code-reconcile-returns-before-read` patches, and `//tests/models:merge_window`, this directory.
The header comment of `.github/ci/jobs/BUILD.bazel` says that when the tool reaches one of a list's files, its job runs all its units whole.
The placement control requires one of the fast job's units to name `//.github/ci/jobs:model-merge-window_steps`, and that data list to hold each Go comparison's package tree and each file outside those trees that a registered code fault patches (`placement` and `affected_code_problems` in `.github/scripts/model-jobs.py`).

The carry leg requires both code faults after its full unpatched comparison, at both depths.
Historical-commit reporting uses retained manager Job records and the default-branch ancestor authorization.
The [shared guide](../README.md#reporting-checked-commits) gives its provenance rules and required deployment settings.

### Regenerating recorded states

Regenerate the four fast-state literals with the pinned tools after a model schema change, before typechecking their importers:

```bash
python3 tests/models/merge-window/generate_fast_starts.py --quint "$QUINT"
```

Set `TMPDIR` to the run's scratch directory.
This generator writes `merge_window_fast_starts.qnt`; do not hand-edit its facts, counts or state fields.
The captured module renders queue and posted-check observations, not model schema fields.
A schema change that preserves those observations does not require recapturing the module.
To record a fresh capture, PostgreSQL and pinned Quint must be available:

```bash
go -C packages/envoy test -count=1 -v -run '^TestCapturedTraceIsAcceptedByTheModel$' ./internal/dispatch/mergewindow -args -update-captured
```

## State and definitions

`Facts.prs` has the instance's numbered pull requests: 1 to 4, or 1, 2 and 4 in the deep module.
Only the dedicated `merge_window_five_test` instance uses requests 1 to 5.
The fifth entries in `initialPR`'s tables give that test branch `p5` and issue `EXAMPLE-1`.
Every search instance retains its existing `PRS` and `HEADS`, with at most four requests.
`DeliveryRank` keeps known/unread, issue presence, issue key, project, resolved priority, the issue's own board rank, the issues whose `blocked_by` names it (`blocks`) and whether it is finished (`finished`).
This is the model's finite source record, not the production `DeliveryRank` layout: production carries resolved `Ranked.Own` and `Ranked.Effective`, and `modelSnapshot` derives them from these source facts through `deliveryrank.RankEach`.

**Delivery rank.** A pull request takes its issue's own rank in one board order across all projects (R1).
An issue's own rank is its board rank in byte order, then its creation time, then its key.
A pull request with no issue ranks lowest.
An unfinished start prerequisite (`blocked_by`) ranks at least as high as each unfinished issue that it blocks (R19).
These are the model's intended rules; `CODE_RANK` retains the historical comparator as a replay control, not as the current production rule.

- `compareRank(a, b)`, which is `compareRankIn(RANK_RULE, a, b)`, puts a pull request with no issue below every issue, and two with no issue equal, and orders every other pair by the issue's own rank, in one order across projects: its board rank, then at one board place its creation time, the earlier above, then its key. So only two pull requests of one issue rank equal, whatever their priorities and projects. Priority orders nothing, so an issue with no priority (the integer 5) takes its board place like any other. The two rank settings of version 37 (`PRIORITY_FIRST`, `BOARD_ALONE`, `Facts.rankOrder`, `settingsInit`) are gone: there is one rule and no setting.
- Each issue's creation time is fixed, so the model adds no creation-time state variable: `CREATED` gives each key's place in creation order.
  The original seven entries keep their values 0 through 6.
  The scripted-only `ACME-10` is appended at 7, after `ACME-2` despite sorting before it in byte order.
  The Go replay fixes `modelCreationOrigin` at the original seven-key origin, so appending a key changes no previous timestamp.
  Distinct creation times leave equal-creation key fallback to `rankProbe`, not to this model instance.
- `blockedByLendersOf` and `effectiveRanksWith` state the `blocked_by` rule.
  Both ends of each lending link must be unfinished.
  A request's issue, read and unfinished, takes the rank of each unfinished issue its `blocks` names, transitively through unfinished links.
  A finished prerequisite takes nothing, and a finished dependent lends nothing, even while its link remains stored.
  Closing or landing a pull request does not finish its issue.
  An unfinished dependent whose rank was not read still lends that unread rank.
  This dependency-derived rank is the subject's own issue rank, before native-stack lending.
  `Ctx.ownRankUnread` caches its unread reasons once per pass from dependency-only rank sets, without native inheritance.
  `ownUnreadIn` adds those reasons to the subject's own unread facts, so `judgeRun` returns Not judged even when every conflict is clean or absent.
  `subjectUnread` also keeps that member's own verdict at a shared head.
  Direct and transitive dependency inheritance preserve the source's existing diagnostic: an unread `rank` remains `rank`, not `blocked-by` merely because it was inherited.
  Uncertainty inherited only through native-stack lending is not automatically the subject's own issue uncertainty; existing run-rank and conflict-question handling still applies.
- `blockedByCycles` finds every request whose unfinished issue dependency closure reaches a cycle, including a stored self-link.
  Such an issue closure supplies a nonempty unread rank set: its rank record with `known: false` and the existing reason `blocked-by`, never a known rank chosen from the cycle.
  Native stack lending propagates that unread source; independent native sources keep their existing rank semantics.
  Only `blocked_by` edges establish these cycles, not native stack edges or a path mixing the two relations.
  A native branch cycle remains a broken landing chain, with the existing unread reason `stack`.
  `Ctx.cyclic` is derived for a pass, not a new state field.
  `ctxUnder` binds one empty-dependency guard: `not(rule.blockedBy) or PRS.forall(n => f.prs.get(n).rank.blocks == Set())`.
  When it holds, `cyclic` is empty and `ownRanks` is `PRS.mapBy(n => Set(f.prs.get(n).rank))`.
  No dependency edges remain, `ownOnly` removes native edges, and reflexive rank comparison leaves each singleton unchanged under `maximalRanks`.
  Otherwise it binds `blockedByCycles(f, rule)` once and supplies that set to both effective-rank calculations and `Ctx.cyclic`.
  Native inheritance still calls `effectiveRanksWith(f, cs, false, rule, cyclic)`, except under the existing `perLayerRank`/`noInheritance` faults.
  Standalone `effectiveRanks` calls supply the same pure cycle calculation under `RANK_RULE`.
  `ownUnreadIn` keeps a cyclic subject Not judged even with no conflict question, and `subjectUnread` preserves that verdict at a shared head.
  A queued subject still stays Queued; a confirmed conflict with a queued holder still names that holder without needing either rank.
  Repository give-way and other missing-fact precedence remain unchanged.
  `capSourceRanks` also keeps a cyclic source unread, and the cap cannot use a known own rank to order unread effective ranks.
  Empty target sets establish no precedence in `ranksAbove` or `entryAbove`; `rankedAboveAll` uses the same unread guard as verdict comparisons.
- A failed read of an issue's `blocked_by` facts (`failedRead(n, "blocked-by", q)`) leaves its delivery rank unread, as a failed read of its rank or its issue link does: the request is Not judged on its own rank, and a request compared with it is Not judged on `blocked-by` where the comparison needs it (R8). The reconcile reads the facts again. `changeBlocking(n, q, finished)`, Dispatch's own record, makes n's issue a start prerequisite of q's issue (none when q is n) and sets whether it is finished: one change of these facts per behavior (`blocking` in `EVENTS`). The start has no `blocked_by` link.
  `changeBlocking` still permits stored cycles; neither its guard nor its budget excludes them.
  `blockedByUnreadTest` covers direct and transitive unread dependency ranks with clean conflicts.
  `blockedByFinishedDependentStopsLendingTest`, `blockedByCycleIsUnreadTest` and `blockedByCycleKeepsQueuedProtectionTest` cover the finished and cyclic boundaries with the existing action bounds.
  These definitions and test names state the intended behavior, not a result for this revision.
- A rank not read is still above none and below none: `compareRankIn` reads no `known`, and its callers ask `known` first (`counts`, `ranksAbove`, `maximalRanks`). Every comparison of the rule reads the pass's rule (`Ctx.rule`, `RANK_RULE` but for the rank control).
- `priority` stays a recorded fact for the historical rank control; current production carries resolved priority for readers, but no window rule ranks by it.
  A `RankRule` records each of the historical comparator's four differences from the intended rule: priority first (`byPriority`), two projects' issues of one priority equal (`projectsTie`), no `blocked_by` rule (`blockedBy` false), and two issues at one board place equal (`byCreation` false; `byCreation` orders them by creation time, then key).
  `CODE_RANK` has all four; no start, event or property reads it.
  `rankControlAt` gives the model's own verdicts on the same facts under `CODE_RANK`, under `CODE_RANK` with two projects' issues of one priority in one board order (`oneOrder`), under `RANK_RULE` without the `blocked_by` rule and without `byCreation` (`ownBoard`), and under `RANK_RULE` without the `blocked_by` rule (`ownRank`).
  A rule without the `blocked_by` rule reads a rank left unread only by a failed read of its `blocked_by` facts as read (`withoutBlockedBy`), reproducing the historical comparator's lack of that input.

The model's start has 1 (P0, project A) at board place B, 2 and 3 (P1, projects A and B) at U, and 4 (P1, A) at a: by board rank the order that priority first gave them before version 41.
At U, 2 (ACME-2), created first, ranks above 3 (EXAMPLE-1), so 2 holds 3, whose change conflicts with 2's head.
The current canonical comparator orders them the same way; the historical `CODE_RANK` control ranks them equal and frees 3.
The finite strings keep byte order, including `B` before `a`.

`readiness` returns ready or not, and the fact it could not read. A closed or landed request is not ready. For an open request it applies root R2 at version 41 and the rows of `TestReadyPullRequest` (plan-window:311-325) in this order:

1. A queued request is ready, whatever is unread, conflicts with the base, or is running or missing. It keeps R25's hold and R4's Queued verdict.
2. An unqueued request whose head conflicts with the base (`baseConflict`) is not ready, with nothing unread, and holds nobody.
3. `factsHead != head` gives Unread `state`.
   Production also supplies `UnreadState` at the same head: `writeWindowFacts` creates a facts row with `unread={state}` (`delivery/window_facts.go`), `windowPullRequest` supplies it where no facts row exists (`delivery/window_snapshot.go`), and a direct read that returns no pull request calls `markUnread` with it (`WindowReconcile.readDirect` and `markUnread` in `delivery/window_reconcile.go`).
   `approvalReadiness` in `ready.go` reads either cause, but the model's `environment` never chooses `state` for `failedRead`; that explicit unread-state input is a gap.

4. An unread `reviews` entry gives Unread `reviews`.
5. With no approval at the head, and none eligible to carry, the request is not ready and nothing is unread. An approval carries across base merges, including conflict-resolving merges, without a resolution read. An own commit, including an own edit in a merge whose parents merge cleanly to a different tree, does not carry an earlier approval. Ready needs no checks fact without a standing approval (plan-window:305).
6. No checks fact at the head gives Unread `checks`: none at all (`checksHead == 0`, the code's `ChecksHead == ""`), or checks read only at another head (`checksHead != head`), which the code's loader does not join to the head (`delivery/window_facts.go`, `c.head_sha = h.head_sha`), so its `ChecksHead` is `""` there too. An unread `checks` entry gives Unread `checks` as well. A view of an older head says nothing of the current one. An unread fact is Not judged, not free (R8).
7. Otherwise the request is ready only when every required check has passed at its head (`checksPassed`): a required check failed, still running or missing there leaves it not ready, with nothing unread. Root R2 at version 41: "A required check that is still running, or has not run, leaves the pull request not ready."

`PullRequest.checkResults` holds each check's result at `checksHead`, one of `CHECK_RESULTS`: `passed`, `failed`, `running` or `missing`; a check it does not name has not run there (`checkResult`). The start has every required check passed at each head. A `pr.<n>.checks` event (`reportChecks(n, result, delivered)`) writes GitHub's head's results, any of the four; `checks(n, failed, delivered)` is its settlement, passed or failed, which the Go sequence replay drives. A push starts the new head's required checks on GitHub (`running`); Dispatch keeps the older head's checks until a checks event or the reconcile records the new head's, so until then its records hold no checks fact at the new head. A request whose approval stands at that head, or is carried to it, then has its checks unread (row 6): it is Not judged on them unless a holder names it, and a request it would hold is Not judged on its state (`pushedHeadWaitsForItsChecksTest`, `pushedHeadUnreadChecksNotJudgedTest`). GitHub's admission (`admissible`, `layerMergeable`) still refuses only a failed required check (`checkFailed`).

`PullRequest.baseConflict` is the head's conflict with the base branch, in actual facts, recorded facts and every posted snapshot.
`changeBaseConflict(n, conflicted, delivered)` sets or clears that fact for every alias at the same head, with the usual one lost-event allowance; a reconcile recovers a lost observation.
A push to a head already occupied reuses that head's answer in each copy of the facts, and a fresh head starts conflict-free.
Base changes and pair-conflict answers keep their old choices; the separate action models changes of the base-conflict answer.
`push` records `resolved`, whether a forward merge resolved a conflict.
`carriedFrom` retains ancestors separated from this head only by base merges.
`resolvedFrom` marks the subset whose suffix includes a conflict resolution.
It is trace and Git-construction metadata, never a readiness barrier.
A later base merge preserves the carry; an own commit or dismissal clears both sets.

An approval in the model stands for an approval that counts.
The carry comparison checks raw reviewer identities and commits, but carry needs no independent resolution review.

In review mode the model's `subject` requires an open, non-draft request that is queued, approved at some commit or has unread reviews, and lands on the default branch or a trunk not read (`merge_window.qnt`, `subject`).
The code's `subject` admits a queued request even when it is a draft; only an unqueued draft is excluded (`window.go`, `subject`).
The model's `initialPR` sets `draft` to false, no action changes it, and the deep module's `prTyped` requires it false, so queued drafts and draft refusal are gaps, not modeled branches.
`mayHold` also includes queue place, approvals and unread reviews when deciding whether a request may be ready; unread reviews do not themselves make it ready (`readiness`).
Check mode's evidence stays a gap ("Record coverage and gaps").

A request approved only at an older head is still a subject of the window, but it is not ready as a holder. `admissible` is a separate abstraction of GitHub's admission: a subject with no failed required check and a passing posted head verdict can enter, also with an old approval. Other GitHub admission requirements are assumed satisfied at that entry.

The directional conflict relation is over `(change head, protected head)`, the conflict worker's answers at `Facts.base`. A push changes the answers that involve its new head and keeps the answers for unchanged inputs. Reusing a head already present reuses its answers. A merge to main changes the base and can change all answers. The answer catalog (`CATALOG`) is the initial edges, no edges, or every pair of **distinct** heads: a commit never conflicts with itself, since git's merge-tree of two identical commits finds no conflict.

`judge` follows plan-window's `Evaluate` steps 3 to 5 (plan-window:399-405) with every trunk `main`. A request Q counts against P when three things are true. Q is ready (a holder), or its readiness has an unread fact. Q is at another head. And one of Q's effective ranks is above every rank that P's change is compared at, a rank is unknown, or Q is an entry already in the merge queue (R25). A conflict answer names a holder, an unknown rank, or the state of an unread Q. A missing answer names the state of an unread Q, and the conflict for any other Q. `state.posted` is keyed by head and keeps both the verdict and the complete `Facts` used for it. All eight bounded heads are checked for current posted verdicts.

`evaluateHead` follows R6 as the window's spec version 15 states it. A head that several pull requests share is judged once, at the rank of the highest-ranked ready pull request at it (`topsAt`, by effective rank). It is held only by a pull request that holds that one, and every pull request at the head shows that verdict, while a queued one keeps Queued. A member whose own stack, delivery rank or readiness fact is unread (`subjectUnread`, R8) keeps its own verdict too, Not judged unless a holder names it, so the head fails ("A member's own unread fact at a shared head, found by the Go replay"). When none at the head is ready, each keeps its own verdict, and the head fails when one is Held or Not judged. Two top requests tie when they have equal effective rank: board rank, then creation time, then key, not merely one board place. The head is then judged at each and is held only when every top request is held, the reading that `topReachesQueue` requires. The rule before that decision stays as `evaluateHeadWith(..., perMember = true)`, the control that must deadlock. Under R7 (version 19) no subject's verdict, and so no head's, is held by a stack mate of another open pull request at its head ("Stacks").

### The window's inputs, Dispatch's records and a lost event

`state.facts` is the window's inputs as they are: GitHub's facts, Dispatch's own ranks, issue links, queue cap and read age, and Dispatch's failed reads. `state.recorded` is what Dispatch holds and the evaluator reads. A GitHub event is delivered or lost:

- A delivered event writes its own fact into `recorded` and wakes the evaluator (plan-window:113, 282-287). A delivered queue move also includes a successful authoritative read of the whole queue. An entry, a landing, a group ejection and a person's removal each replace every recorded membership bit through `readQueueMembership`.
- A lost event writes nothing and wakes nothing, and a later unrelated event carries no lost fact. A successful queue read repairs lost membership only, never an unrelated approval, head, check, stack or rank. The reconcile reads the other facts.

Rank and issue-link changes are Dispatch's own records (`api.EventsChannel`, plan-window:44), and a failed read is Dispatch's own write, so neither can be lost. `reconcile` stands for the window reconcile (`WindowReconcile.Pass`, `delivery/window_reconcile.go`) and the delivery reconcile's head pass (`reconcilePullRequestHeads`, `delivery/reconcile.go`). It records GitHub's facts, clears the unread entries its reads cover, and schedules an evaluation. It is enabled while Dispatch's records differ from the inputs or an unread entry stands.

The evaluator posts from `recorded`. A post made on records that lack a lost event is never current, so the properties do not read it, and `staleBecomesCurrent` requires the reconcile and a later evaluation to replace it.

A failed read marks a request's rank or issue link, its `reviews` or `checks`, or the conflict answer for the pair the evaluator asks about: the heads that Dispatch holds for request n and another request q. A pass asks every needed conflict question again (plan-window:409), so the pass after a failed answer reads it again, and that answer no longer fails. A pass that posts with a failed answer schedules the next pass.
`Evaluator.ask` in `evaluator.go` instead reuses successful and deterministic stale-stack answers kept at the same base (`Evaluator.memo`, `workerMemo` in `evaluator_state.go`), and sends only the needed questions with no kept answer.
Other failed answers are not kept and are asked again at a later pass.
The model's `evaluationFacts` removes previously posted unread-conflict observations before judging the next pass; it does not model the memo or the worker transport.
No real-effect model replay exercises the failed-answer retry ("Not bound").

A failed queue read is not represented separately from the queued Boolean. The model therefore does not check the code's unread queue place (`UnreadQueue`, `QueueStay`, and the `QueueHead` that the queue rule's change adds). A lost dequeue is an older recorded snapshot, not a failed read. The evaluator still reads only `recorded`; it does not look through a lost event into external reality. `queueReadClearsLostDepartureTest` covers how the next successful full queue read replaces that stale membership.

Computation and posting are one atomic model step. Overlapping passes, partial write failures and reordered responses inside a pass are not modeled.

### The queue

The external queue builds consecutive prefix groups in order, with independent group results and at most `BUILD_LIMIT = 3` groups. GitHub merges the front of a passed group, at most `MERGE_LIMIT = 2` requests: a passed group of three lands two and leaves the third queued, and the groups are built again. A failed or timed-out group ejects its final request. Queue changes invalidate built groups. A queue exit records both its members and its cause: landed, closed, group failed, group timed out, head pushed, or removed by a person. The no-removal observation compares the queue before and after the evaluator's step, and does not trust a persistent exit-cause label.

### Entries already in the merge queue

The window's spec, R25, says: "A pull request whose head conflicts with an entry already in the merge queue waits, whatever that entry's rank, until that entry leaves the queue. The window names that entry as the holder." The conflict is the one the worker answers for R3, asked about the entry's head.

- **The hold** (`queueHolds`, `judgeRun`). An entry holds when it is queued and lands on the default branch. `judgeRun` asks about it at any rank, and whether or not its trunk was read; it names it as the holder when the layer's change conflicts with its head and its trunk is known, and otherwise, on that conflict, reports the entry's unread state (R8), never a new success. A queued request is ready, so it also holds by rank where it ranks above.
- **The exceptions stay.** These hold nothing for each other, queued or not: a request at the same head or at the layer's head, the layers of one stack, and a stack mate of another open request at the subject's head (R7). A queued subject keeps Queued (R4), so one queued entry never holds another.
- **A shared head.** A shared head is judged at its top ready request (R6), so a top request whose head conflicts with a lower-ranked queued entry holds every unqueued member (`queuedEntryKeepsTheStackAndHeadExceptionsTest`). At a head where a request is itself queued, the one check stays successful for that stay (R4). When the queued member is the head's top, an unqueued alias shows the queued top's diagnostic, free, and that gives no new success (`queuedAliasAtAConflictingHeadTest`).
- **The properties.**
  - `holdersHigher` accepts an entry already in the queue as a holder at any rank (`inQueue`).
  - `highestNeverHeld` lets a top request be held only by entries already in the queue.
  - `queuedConflictNeverFree` says that no current posted verdict frees a request whose head conflicts with an entry (queued, or one whose trunk read failed) while that entry stays queued. Its queued-stay exemption is per member, only where the member's judged top is itself queued; a member whose judged top is unqueued is still covered.
  - `holderEventuallyReleased` needs no change, since a queued holder is ready.
- **The fault.** `no-queue-hold` (`noQueueHold`) restores the rule before R25. It frees a ready request whose head conflicts with a queued entry of equal or lower rank, and it must violate `queuedConflictNeverFree`.

### Stacks

A stack is a run of layers that one merge lands (the window's spec, R7). Each pull request carries the code's fields. These are its head branch `headRef`, its base branch `baseRef`, the stack number `stack` (0 for no stack), and `stackKnown`, which says the stack was read at that head and base. The one repository's default branch, `main`, is every stack's trunk here.

- **Trunk** (`trunkOf`, `trunkKnown`; plan-window:399, `Evaluate` step 1). A stack read at the head and base gives its trunk. A read that found no stack gives the pull request's own base, so a pull request based on another branch with a known empty stack is no subject and holds nothing. A stack that was not read leaves the trunk unknown, unless the base is the default branch. A pull request whose trunk is unknown is still a subject, and its verdict is Not judged with the unread fact `stack`.
- **The landing run** (`chainOf`, `layerOn`; plan-window:400, step 2). The walk steps down by base branch to the trunk and answers the layers bottom first. It breaks in three places: where a step finds no open pull request (a closed lower layer, or a base branch no open pull request heads); where it finds two open pull requests on that head branch (an ambiguous branch, which the code steps onto neither); and where it returns to a layer it already walked. A broken chain is Not judged. The walk steps onto open rows only, as `ReadWindow` reads them (plan-window:138). PRS bounds the walk, so a chain of more layers than the instance has stands for the code's cap of 30.
- **One stack** (`sameStack`; Decision 16). Two pull requests are in one stack when they share a stack read at both their heads, or when one's chain reaches the other, so a lower layer needs no stack fact of its own. Neither counts against the other, whichever way they conflict.
- **Inheritance** (`lendersOf`, `effectiveRanksWith`, `stackRunValid`; R7). A lower layer takes its own rank and each ready upper layer's rank while the validated run still needs it, the ranks the upper layer takes by the `blocked_by` rule included. Validation requires a whole chain, the upper layer's stack read at its head and base, no layer read in another stack, and readiness on the default trunk. A lower layer needs no stack read of its own. `maximalRanks` removes only known strictly dominated members, under the pass's rank rule: equal complete ranks and unread ranks stay, and an upper layer's rank of another project at an earlier board place removes the lower layer's own (`nativeStackMixedProjectsTest`). A change of readiness or stack recomputes the inheritance, and no board place is written.
  `nativeLendingLayers(f, cs)` maps each potential lender to its chain's layer set when `holds` and `stackRunValid` both hold, and to the empty set otherwise.
  `effectiveRanksWith` binds that pure map once per calculation and reuses it for every subject through `lendersFrom`, which keeps `u != x` and membership of `x`.
  With `ownOnly`, it skips the native map calculation and native lending stays empty, without reading the empty map.
  `lendersOf` derives the same facts through these helpers for the cap and one-off assertions.
  The full `PRS.fold` source closure, dependency-cycle handling and `maximalRanks` stay unchanged; no state or `Ctx` field is added.
- **The run's rank** (`runRanksIn`, `judgeIn`; R7). Each layer's change is compared at the maximal union of its ready layers' effective ranks. With no ready layer, each change uses its own layer's effective ranks. A lower layer requested alone inherits from ready upper layers too, so its own check cannot block the ready run above it. A conflict holder by rank must rank above every member, and no rank or member is selected by map order.
- **A shared head that a layer joins** (`judgeIn`, `stackMates`, `openAt`; R7 version 19). A subject is not held by a stack mate of another open pull request at its head, a subject or not: a merge of the head lands that pull request, which the mate's stack lands as one of its layers. Stack mates are read now: one stack read at both heads, or one's valid run (`stackRunValid`) that lands the other. A stack that was not read, a broken chain, or a layer read in another stack takes no holder out, so it gives no new success (R8). `oneStack`, which also reads a broken chain's reach, still keeps a subject's own stack out of its verdict. Every other holder stays and is named. The window's code reads the same facts (`joinsStack`, `stackMates` and `stackRun` in `window.go`).
- **A stack's merge** (`layerMergeable`, `runMergeable`, `admissible`). GitHub merges a layer only when it and every layer below it meet the stack base's rules: open, not a draft, approved or queued, no failed required check, and a linear chain. It adds the whole run to the queue in order. A pull request that leaves the queue other than by landing takes every queued layer above it out, and a layer that lands rebases the layer above it onto the trunk (docs.github.com/en/pull-requests/reference/stacked-pull-requests: "Merge requirements", "Merging through a merge queue" and "Rebasing", read 2026-11-30). The window's own check is one of the required checks GitHub reads for every layer once that check is required (plan-window Decision 15), so `admissible` asks that every layer's head carry a passing posted verdict. `REQUIRED` never holds the window's own check (plan-window Decision 5). The window therefore cannot make `runMergeable` false by holding a layer, and `topEnters` keeps its premise free of the window's own verdict.
- **A restack** (`restack`). An open pull request that is not queued changes its base branch and its stack, at most once per behavior. This is GitHub's `pr edited` and the `stack` object that each `pr` envelope of a stacked pull request carries (plan-window:285-286). So the unrestricted model reaches stacks from a start that has none, and `merge_window_full` and `merge_window_deep` check every property over behaviors with stacks.

What the model leaves out here, each a named gap:
- A stack whose trunk is not the default branch. Its layers are no subjects and hold nothing, which the model does not exercise.
- The conflict answer's dependence on the layer below (`Below` in `ConflictKey`). The model's answers are a directional relation over heads alone, chosen freely from the catalog.
- The new head that a rebase writes. The model does not change it.
- GitHub's allowance for a merge group to exceed its size by half to keep a stack together. The model may land a prefix of a run and rebase the rest.
- A base change of a queued pull request.
- Two open pull requests on one head branch, and a layer read in another stack. `layerOn` and `stackRunValid` answer these as the code does, but no action of the model reaches them, since its head branches are fixed and distinct and its stack numbers are 0 and 1. Only `stackAmbiguousBranchBreaksTheChainTest` and `nativeStackOtherStackLendsNothingTest` reach them.

### The queue cap and the read gap

The cap, tail-removal and read-gap rules use the record shapes of cybermonklabs/legion#7274 and #7256, read at `331506f98` and `e6e895757`: `Snapshot.QueueCap`, `CapWait{Length, Cap, Above}`, `PullRequestVerdict.Wait` and `LowerLayer`, the kinds `WaitsForCap`, `WaitsForLayer` and `GivesWay`, `TailRemovals`, and `GitHubReadBound` with `now - ReadAt > GitHubReadBound`. The model states the semantic rules below, not a copy of that code. The conformance replay compares them with the implementation ("Trace contract for the Go replays").

- **The cap** (R26; `Facts.queueCap`, `configureCap`, `capIn`, `verdictsIn`). A cap is a setting of the repository, 0 for none, which keeps the rule before R26. The environment sets one of `CAPS` (1 or 2) once, on a repository with none; changing or removing a cap is a gap. The cap is the window's last rule: it judges the heads every other rule passes (`capCandidate`: no request at the head is queued, and every subject at it is free), and only while the repository as a whole can be judged. The queue's length counts every entry, one a client put in against the window's verdict too. A request at the head of a queued one takes a place first, since that head's check stays a success. With a place for every request the cap judges, every head is freed and no rank is compared. Otherwise the heads take places in order (`capOrder`, `capBefore`): heads with a ready request first; among them each head before every head whose effective ranks its own are above (`capRanksAt`: the effective ranks of its layers, `capLayersAt`, the ready layers of its ready requests' runs, R6's top and R7's run, or each request where none is ready); between two heads neither is above by effective rank, the one whose own ranks are above (`capOwnAt`, R1's total order; "Heads of one effective rank" below); and among heads that no remaining head is before, the lowest number first, as the code orders heads of one effective and own rank when no time of readiness is recorded. Each head takes a place for each request of its run that is not yet freed (`capBelow`): GitHub queues a layer with every layer below it, so a run's lower layers take their places with it, and a lower layer freed by an earlier run takes no place again. The first head that finds too few places waits for the cap, and so does every head after it, each with the queue's length, its cap and how many wait above it (`CapWait`). A run that takes more places than the cap takes them when it is first and the queue is empty. A head with a rank source not read, its own rank or issue link or that of a layer lending it its rank, takes no place and is Not judged, naming it (`capUnreadAt`), as the code sets aside a candidate with a source whose `Rank` is not `Known` (`queuecap.go`, `admit`). A head whose run needs a layer at a head that is neither a candidate nor kept a success by a queued request waits for that layer (`waits-for-layer`, naming it). Two requests freed for two places may enter in either order.
  `queueCap` is configured, not necessarily enforced.
  `Facts.windowRequired` records whether the base's required checks include the exact merge-window name; `enforcedCap(f)` is the configured number only while that fact is true, and otherwise 0.
  `REQUIRED = Set("ci-ok")` remains the separate readiness-check set.
  The ordinary start requires merge-window so every pre-existing capped scenario still enforces its cap.
  `changeWindowRequired(required)` represents changed base rules observed by a successful complete reconcile, including `readRules`.
  It updates both facts copies, renews the complete-read age and wakes evaluation; it is not a lost webhook or a fabricated default for an absent rule read.
  Its new `window-required` budget is two changes, enough for required→optional→required from the ordinary start and optional→required→optional from a directed optional start.
  All pre-existing event bounds stay unchanged.
  While optional, verdicts equal the non-cap rules, including conflict, rank-unknown and queued-entry holds; a full configured queue causes neither a cap hold nor tail removal.
- **R26's ordering**, which `capByRank` states.
  A layer that waits for a lower layer of its stack that is not freed is not freed by every other rule in R26's sense, since R7 judges a stack by the run it would land, which cannot land while its lower layer is not ready: it takes no place and counts above no one (`capLands`).
  The code's `capOrder` first respects lower-layer dependencies, then puts ready candidates first, compares each source's effective rank and then its own rank through `CompareRank`, and breaks remaining ties by the earliest recorded readiness time and then the request number (`queuecap.go`, `capOrder`, `readyBefore`).
  The model's `capOrder` and `capBefore` compare effective rank and then own rank under `RANK_RULE`, with the number in place of readiness time (`headNumber`).
  Under the historical `CODE_RANK` control, own ranks order nothing the effective ranks leave equal ("Trace contract for the Go replays").
  In both, the first head that does not fit stops the heads after it (`queuecap.go`, `admit`; `merge_window.qnt`, `capIn`).

- **The one tail removal** (R4 and R26; `removeTail`, `tailBehindBuilds`, `tailRemovalAllowed`, `windowExitAllowed`, `State.tailPending`, `State.capStarted`). First enforcement, not configuration while optional or the replay's first moment, opens the initial operation. `firstEnforcement` remembers that enforcement started, including when it first starts during give-way; an already-enforced initial state is not a new first enforcement. Entry, give-way or the operation itself closes `tailPending`, and neither recovery nor a later required-check toggle opens another operation. The entries behind every built group leave tail first; with no group every entry leaves. Built entries and their groups stay. The operation requires an enforced cap, a complete read and no give-way. `windowNeverDequeues` observes the actual before/after queues of each window step, whatever exit label it records, and permits only this one complete tail removal.
- **The read gap** (R8; `Facts.readAge`, `Facts.everRead`, `readGap`, `wholeRepoKind`, `givesWay`). The read age counts read gaps since the repository's last complete read of its queue and approvals, or since the window began to watch a repository it never read. `READ_GAP` gaps stand for the 15 minutes: an age of `READ_GAP` is at the bound and gives no way, and an age past it gives way, as `now - ReadAt > GitHubReadBound` does. Dispatch's own clock ages its records and GitHub's facts alike, and its pass wakes the evaluator; a behavior passes at most `READ_GAP + 1` gaps. Past the gap every request not queued gives way, before any rule that holds it is read: its verdict is `gives-way`, a success that names the unread fact `repository`, and no hold applies, the conflict's and the cap's included. A repository never read completely is Not judged on `repository` within the gap and gives way past it. Only the reconcile's complete read (`readGitHub`) renews the age; a partial failed read renews nothing and gives no way, and neither does the queue read a delivered queue event triggers (`readQueueMembership`), as in #7256 only the complete reconcile writes `read_at` ("The queue cap and the read gap against the producers' code"). After a complete read the reconcile schedules a pass, which judges every head again.

What the model leaves out here, each a named gap: the code's recorded queue (`Snapshot.Queue`, its entries' states, places and GitHub's positions, and its refusal of a torn or old read), the pull requests on their way into the queue and the runs kept as published (`onItsWayIn`, `keptAsRecorded`, `kept`, `Snapshot.Published`), the time each request became ready (`Readiness.Since`, which orders heads of one rank in the code before their numbers), the admission list (`Evaluation.Admissions`), the order of the posts (`postOrder`, `HeadVerdict.Rank`), a change or removal of a cap, the stored `watched_at` of a repository never read, and the queue entry a client put in against a held verdict (`AgainstHeld`), which counts against the cap here as there.

## Bounds and fairness

The unrestricted initial state has four open subjects, two of them initially ready, two projects, distinct heads and a directional conflict relation, with every required check passed and no `blocked_by` link. This is one explicitly chosen finite initial configuration, not an enumeration of every possible initial configuration. The deep module starts from the same state without request 3.
The separate five-request directed regression does not widen these search instances or their bounds.

| State | Bound |
| --- | --- |
| Pull requests | 1, 2, 3, 4; the deep module 1, 2, 4 |
| Assigned priorities | 0, 1; unassigned is encoded as 5 |
| Projects | `A`, `B` (and `""`, the project of a pull request with no issue, `noIssue`) |
| Rank rule | One rule, board rank, then creation time, then key, with the `blocked_by` rule (R1 and R19), and no setting: every start reads it. The rank control's rules (`CODE_RANK` and the three between) are read by no start, event or property |
| Issue keys and creation | Native instances retain `A`, `B`, `ACME-1`, `ACME-2`, `ACME-3`, `EXAMPLE-1` (and `""` for none), with their original `CREATED` values 0 through 6. Scripted-only `ACME-10` is appended at 7, after `ACME-2` despite its earlier byte-order key; no state variable holds a creation time |
| Board ranks | `B`, `U`, `V`, `a` (and `""`, the board rank of a pull request with no issue, `noIssue`, at place 0 of `BOARD`) |
| Heads | 1 through 8; the deep module 1 through 6; sharing a head is allowed |
| Main/base versions | Initial 0, at most five advances: one external advance and at most four queue merges (three with three requests) |
| Required checks | One representative readiness check, `ci-ok`, with passed, failed, running or missing result; the separate Boolean `windowRequired` records whether the base also requires merge-window, which never counts toward readiness |
| Concurrent built groups / requests merged at once | 3 / 2; the deep module takes a group's landing or ejection as one step ("The deep module") |
| Push; approval; dismissal; check result (any of the four); rank change; issue-link change; `blocked_by` change (`blocking`); close; reopen; failed read; person's removal; external main advance; base or stack change | Each at most once per behavior, across all requests |
| `blocked_by` facts | From ordinary `initialFacts`, no link at the start and one change per behavior allow at most one link; the `quint test` cases include two-link chains. The arbitrary typed starts of `merge_window_deep.qnt`'s `inductiveInit` choose `blocks` for each facts copy and also admit multi-link facts. This states the start's scope, not a passed induction proof |
| Base-conflict changes (`base-conflict`) | At most `BASE_CONFLICT_CHANGES = 2` per behavior, across all requests: enough to set and then clear a conflict with the same action |
| Lost event | At most one per behavior, on any GitHub event: a review, a settlement, a base-conflict observation, a push, a close, a reopen, a push to main, a base or stack change (`restack`, `lossAllowed`), an entry, a landing, an ejection or a person's removal |
| Passed group results | Not counted. A built group passes at most once, and groups are built again only after a queue change (an entry, a landing, an ejection, a push, a close or a person's removal), of which a behavior has finitely many |
| Failed / timed-out group results | At most one of each per behavior |
| Base branches and stacks | `main` and the four head branches; stack 0 (none) or 1 |
| Queue cap | No cap at the start; at most one cap set per behavior, of 1 or 2 |
| Required-window observations | At most `WINDOW_REQUIRED_CHANGES = 2` complete rule-read changes per behavior, in either direction |
| Read gaps | At most `READ_GAP + 1` = 2 per behavior, so the read age passes the bound once; the reconcile's complete read renews it |
| Tail removal | At most once per behavior, after first enforcement and before any subsequent entry or give-way; no removal while optional |
| All counted events together, including the loss | At most 23 per behavior: the previous 21 plus two `window-required` changes; all previous individual budgets are unchanged |

System actions do not spend the environment budget, except that a lost event on a queue move spends the one loss. Queue-result counters are separate from pushes and check results. A stutter is always available, including after all finite work is exhausted, so the end of the bounded environment is not reported as a deadlock. The tail removal has no fairness: a behavior may never remove the tail, and no liveness property needs it, since the queue drains by its own fair results and a freed place goes to the highest effective rank.

Three parts of the state are kept lean so that TLC can enumerate it, and no property reads them. A post for a head with no subject is stored in one canonical form, since every reader asks `present` first. Passed group results carry no counter, and there is no total environment counter. The witnesses' history is kept as flags: `entered` and `freed` say whether a request entered and whether a held member was freed. The set of held members `wasHeld`, which `freed` needs, is emptied once `freed` is set.

The temporal properties assume weak fairness of these actions:

- `evaluate`: a continuously pending pass eventually runs.
- `reconcile`: a continuously needed read of GitHub eventually happens.
- `enterN(n)` for each request n: a continuously admissible request eventually enters. Each chooses inside whether its `enqueued` event is delivered.
- `build`, `resolveGroup`, `mergeGroup` and `ejectGroup`: queue work that stays enabled eventually happens. Fairness includes obtaining a group result, not only processing a result already received. The deep module has no group steps and assumes weak fairness of `queueResult`: a nonempty queue eventually lands or ejects a request, which is what the four give.

These assumptions permit any finite lag, and there is no wall-clock deadline. Without the corresponding fairness, lag may be infinite. The environment bounds keep perpetual pushes or readiness changes from being mistaken for a failure of the window's progress rule. Each property is written `fairness implies property`, the form that a TLC `PROPERTY` checks.

| Temporal property | Removed fairness in its negative control |
| --- | --- |
| `staleBecomesCurrent` | `staleWithoutEvaluator` removes `evaluate`; `staleWithoutReconcile` separately removes `reconcile` |
| `holderEventuallyReleased` | `holderWithoutEvaluator` removes `evaluate` |
| `readyReachesQueue` | `readyWithoutMerger` removes every request's entry |
| `topReachesQueue` | `topWithoutMerger` removes every request's entry |

`holderEventuallyReleased` is stated for held request 4 and holder 2. If holder 2 stays unready, a later posted verdict must stop naming it, and a merge or close makes a request unready. If holder 2 becomes ready again before another verdict, the window judges the current facts instead of publishing a verdict for the lapse. A queued holder is ready, so the property asks nothing of an entry already in the queue until it leaves.
`readyReachesQueue` checks each request and observes actual queue membership, not a history flag saying it entered once before. `topReachesQueue` checks each request that is ready with no ready request ranked strictly above it, whose run GitHub would merge: it reaches the queue, unless it stops being that first. An entry already in the queue can hold it too, until that entry lands or is ejected, which the queue's fairness gives. Each temporal property's body (`staleSettles`, `readyEnters`, `holderReleased`, `topEnters`) is written once in `merge_window.qnt`, and each module runs it under its own fairness.

### The deep module

`merge_window_deep` is the full environment for TLC: every environment action of R5 with its per-behavior bound and the one lost event, with the evaluator, the reconcile, every request's merger, the queue and the stutter. It instantiates `merge_window` and names its properties, so a planted fault patches the call it runs, and each property reads the same definitions as in the simulator's module. It reduces the state in three ways, and none of them loses a behavior that a property reads:

- **Three requests: 1, 2 and 4.** R3 allows 3 to 4. These three keep:
  - both assigned priorities and three board places (1 at P0, board B; 2 at P1, U; 4 at P1, a);
  - a ready holder above a held subject that conflicts with it (2 over 4, the pair that `holderEventuallyReleased` names);
  - the race: 1 enters and its `enqueued` event is lost, then 2 enters on its stale Free post;
  - the shared-head deadlock of the old rule: main moves so that every pair of distinct heads conflicts, 1 moves to P1 at board rank V between 2 and 4 and is approved, and 4 is pushed onto 2's head.
  Project B is reached by a change of issue link. Head 3 stays as a head with no request and its initial conflict answer (3, 2). The deep module starts from the model's start, `init`, as every module does: there is no rank setting to double it.
- **Heads 1 to 6.** Head 5 is the older head of the approvals of 1 and 4, so a push there brings an approval to the head. Heads 6, 7 and 8 carry no request, no approval and no initial conflict answer, and every catalog answer treats them alike (no edge, or an edge with every other head). A behavior pushes at most once, so it reaches at most one of them. A behavior that pushes to 7 or 8 is the behavior that pushes to 6 with the head renamed: every property reads a head only through the requests at it, and a post for a head with no subject is the same canonical post. No such symmetry holds among the requests: each starts with its own rank, approval and conflicts.
- **GitHub's merge queue by its effects.** In the full model a group is built, gets its result, and is merged or ejected, in separate steps. With three requests every prefix group fits under `BUILD_LIMIT = 3`, so the group steps can have exactly these effects on the queue: the first request lands; the first two land (`MERGE_LIMIT = 2` binds on a group of three); or the request at any place is ejected for a failed or a timed-out group, at most one of each per behavior. The deep module takes each effect as one step, `queueResult`, through the same `landing` and `ejection` as the full model, with the same loss and budgets. What the group steps add in between is the groups themselves and the evaluator wake of each group result. One window step reads the groups: the tail removal leaves the entries GitHub builds (`tailBehindBuilds`), and `windowNeverDequeues` checks it. Here no group is built, so the removal takes every entry; the removal behind a group GitHub builds, where only the entries behind it leave, is checked on the full environment by the simulator (`merge_window_full`), on the fixtures' `cap-tail` start by TLC, and at `ci` by `tailRemovalTest`. Membership, which R25's hold reads, changes only at a landing, an ejection or that removal. A wake changes nothing when no pass is already pending, because Dispatch's records are then those of the last pass, which posted the verdicts a new pass would post. Only under the planted fault `window-dequeues` would that pass remove a queued request, and an entry's own pass reaches that anyway.

The deep module reaches stacks the same way the full model does, through the restack event: a pull request takes another's head branch as its base, and the two then land as one run. Its base branches are `main` and the four head branches of the unrestricted instance. So a base of `p3`, whose pull request the deep instance leaves out, is a base branch that no open pull request heads: a broken chain, which the code answers with the unread fact `the stack of #P`. Its typing lemma holds the stack fields, and both Apalache starts choose them.

A present post keeps its full copy of the facts. `current` compares them with the inputs, and a stale post's facts decide whether it becomes current again (a close and a reopen restore the facts), so a smaller record would change which posts the safety properties read.

### Induction predicate and finite carriers

Two candidate inductive invariants share their typing lemmas: both copies of the facts are typed (`factsTyped`) with equal read ages (`readAgesAgree`), the queue is consistent (`queueConsistent`), and the bookkeeping is typed (`bookkeepingTyped`).
`strengthened`, the primary candidate (`inductiveInvariant`), calls them through `typedState`, which also excludes both sticky violation flags, `badEntry` and `badWindowExit`; it adds the posts of one evaluator pass (`postsOfOnePass`) and the first transitions (`earlyPrefix`).
`holdersSound` (`holdersInvariant`) calls them without `typedState`: it excludes `badWindowExit`, leaves `badEntry` free, and keeps each present post's verdict sound against the facts it was computed from (`verdictSound`).
Each Apalache start admits exactly the states of its candidate: `inductiveInit` builds the posts with `postAll` and enforces `typedState` and `earlyPrefix`, and `holdersInit` enforces `holdersSound`.

The two Apalache starts choose every field but the base versions from finite carriers of `merge_window_deep.qnt`, beside the typing sets of `prTyped`, `factsTyped`, `bookkeepingTyped` and `verdictSound`:

- `COPIES` = {0, 1, 2}: the copies of the facts in `inductiveInit`, 0 GitHub's, 1 Dispatch's and 2 the one pass whose posts `postAll` makes; `KEYS` = `COPIES` × `PRS` keys each request's fields in each copy.

- `QUEUES`: the empty queue and every list of one, two or three distinct requests.

- `WAITS`: every cap wait whose length and `above` are each 0 to the number of requests and whose cap is one of `CAPS` or 0; `noWait`, with all three 0, is the wait of a verdict that waits for nothing.

- `ALL_COPIES` = 0 to 7: the copies of the facts in `holdersInit`, 0 GitHub's, 1 Dispatch's and h + 1 the facts of the post at head h, for heads 1 to 6; `ALL_KEYS` = `ALL_COPIES` × `PRS` keys each request's fields in each copy, and `MEMBER_KEYS` = `HEADS` × `PRS` keys each post's member fields.

- `CAUSES`: `none`, `head-pushed`, `closed`, `landed`, `group-failed`, `group-timed-out`, `person`, `window` and `window-tail`; `ACTORS`: `none`, `github`, `person` and `window`; `none` is the cause and the actor of `emptyExit`, the exit record of a step that records no queue exit.

- `STATUSES` = {`open`, `closed`, `landed`}; `RANK_UNREAD` = {`""`, `rank`, `issue`, `blocked-by`}; `ISSUE_KEYS` = {`""`, `A`, `B`, `ACME-1`, `ACME-2`, `ACME-3`, `EXAMPLE-1`}.

- `PROJECTS` = {`""`, `A`, `B`}; `PRIORITIES` = {0, 1, 5}; `UNREAD` = {`reviews`, `checks`}, from whose subsets each request's unread facts are chosen.

- `PAIRS` = `HEADS` × `HEADS`, including equal heads, with `HEADS` = {1, 2, 3, 4, 5, 6}; `BASE_REFS` = {`main`, `p1`, `p2`, `p3`, `p4`}.

- `KINDS` = {`free`, `held`, `not-judged`, `queued`, `waits-for-cap`, `waits-for-layer`, `gives-way`}; `holdersInit` chooses each member's verdict kind from this set.

- `REASONS` = {`""`, `rank`, `issue`, `blocked-by`, `state`, `reviews`, `checks`, `conflict`, `stack`, `repository`}, from whose subsets `holdersInit` chooses each member's unread reasons.

- Both starts choose `counts` as maps from `EVENTS` to `0.to(READ_GAP + 1)` = {0, 1, 2}, and their transition counter `t` from `0.to(3)` = {0, 1, 2, 3} (`inductiveInit`, `holdersInit`).

- The remaining choices use Booleans, subsets of `PRS` = {1, 2, 4} or `HEADS`, checks-head 0 for none, stack 0 or 1, and the main module's `REQUIRED` = {`ci-ok`}, `CHECK_RESULTS` = {`passed`, `failed`, `running`, `missing`}, `BOARD` keys = {`""`, `B`, `U`, `V`, `a`}, `CAPS` with 0 added = {0, 1, 2}, and `READ_AGES` = {0, 1, 2} (`inductiveInit`, `holdersInit`, `mkFacts`; `merge_window.qnt`).

- The base versions are the exception: `inductiveInit` chooses each copy's `base` from `COPIES.setOfMaps(Int)` and `holdersInit` from `ALL_COPIES.setOfMaps(Int)`, and `mkFacts` keeps the chosen integer.
  `Int` is no finite carrier, and nothing bounds the choice: `factsTyped` reads no `base`.
  The model reads a base only by equality, in `push` and where whole facts are compared, and adds one to it in `mainMoves` and `landing`.

These carriers bound every field of the candidate starts of the three-request instance but the base versions; they prove nothing for another instance or size.

Three restrictions exclude unreachable states from the candidate induction starts. They change no action, bound or property, and keep every reachable state:

- `readAgesAgree`: the actual and the recorded read age are equal. The start sets both to 0, `readGap` adds one to each, the reconcile's complete read sets both to 0, and every other step, a lost event included, leaves both as they were. Before, both candidates admitted actual age 0 with recorded age 2, and `readGap`, whose guard reads the actual age alone, took the recorded age to 3, outside `READ_AGES`.
- `REASONS`, the unread facts that `verdictSound` lets a verdict name, now holds `reviews` and `checks`, which a request's own readiness names (`ownUnread`). Before, `verdictSound` refused the post the evaluator makes after a failed read of a request's reviews or checks, so `holdersInit` left out reachable posts and an evaluator step to such a post broke `holdersSound`.
- `earlyPrefix`: counter 0 is the start itself (`START`), and no state before counter 2 has raced. It holds at the start. One step from the start races no request: every post of the start is current, so an entry its posts admit passes on the facts too. Every step raises the counter, which stays at 3 once there, so no later state is at counter 0 or 1. A race at counter 2 or 3 stays admitted. Before, `strengthened` admitted `raceEntry` at counter 0, so it implied neither `noRaceInOneTransition` nor `noRaceInOneTransitionDeep`.

`merge_window_deep_test.qnt` has a case for each correction ("Results at this revision"). The cases evaluate the predicates on concrete states and prove nothing: no start, step or implication row has passed for the corrected candidates.
The 201 s initialization and 1,096 s implication measurements below are historical, not passes of the current predicate.

The cap representation keeps the existing finite carrier and every closure round.
In `capIn.runOf`, each `HEADS.fold` round now filters `HEADS` for membership in the old accumulated set or in a needed set of an accumulated candidate.
All heads and every `needs[h]` are already in `HEADS`, and `cands` is a subset of `HEADS`, so this is the same set recurrence; `needs.get` is still applied only to candidates.
This representation adds no universe, typing assumption or initializer restriction.

The finite-carrier encodings are a performance hypothesis supported by this value-equivalence argument, not a completed proof or a measured capacity fix.
The one-step 200 GiB `inductiveInvariantStepRemoveTail` checks before and after the readiness change ended with structured Quint `status=failure`, message `new HashMap table size -2147483648 exceeds maximum`.
The exact overflowing backend map is unknown.
The bounded-result reader now retains a structured failure message in `NORESULT` diagnostics; a backend failure is neither a property counterexample nor a detected fault.
No repaired induction proof or backend-capacity result is claimed here, and every registered proof/fault selector, bound, census row and fairness assumption remains unchanged.

The evaluator binds repeated values so that Apalache encodes each value once.
Apalache puts an operator's argument at each use of its parameter, and keeps a nullary `val` as one value ([ADR-018](https://apalache-mc.org/docs/adr/018adr-inlining.html)).
Three rules follow, and each keeps every value:

- **A large argument is bound to a `val` before the call.** `verdictsOf` binds `ctxOf(f)`, `ctxWith` binds `chainsOf(f)`, `postAll` binds its facts, and `postsOfOnePass` binds `passFacts(posted)`, which inlining had put at 9,975 places of `postAll`. The `val` names a value the expression already computed.
- **A set is tested by comparison, and read by membership in a constant set.** A test that a set is empty or has one element compares it with `Set()`, or asks whether one element is its only one, in place of counting it. A fold or a flatten over a set the facts choose becomes a fold or a filter over `PRS` or `HEADS` that keeps the members of that set, which `PRS` or `HEADS` holds; the fold picks the same element, since no two candidate heads share a head number.
- **Each request is judged once per pass.** `judgeIn` reads no head, so `verdictsIn` and `capByRank` judge every request once (`judgedIn`) and each head reads its subjects' verdicts from that map (`evaluateHeadFrom`). Before, each head judged its own subjects, so Apalache encoded `judgeIn` for each head and each request.

Together they take `inductiveInvariant` from 3,816,496 expression nodes after inlining to 28,833, and `inductiveInit` from 1,997,250 to 30,130 (`quint compile --target=json`, counted with ADR-018's rules). Apalache's inlining pass fell from 5 to 7 minutes to under one.
They are not enough for a proof: from `inductiveInit`, with zero steps, one step of `stepEvaluate` and `holdersHigherFromInductiveStart`, the start still did not translate within 3,600 s and a 176 GiB heap, and the cap walk alone overflowed Z3's table. No induction row has passed.

## Properties and implementation boundary

Every Quint row below is **design-only**: no Go replay asserts that named Quint property against production state at this revision.
For each such row, "Modeled observation" describes the predicate's model state or definition, and "Production function or boundary" identifies the corresponding implementation path, not a Go binding.
The state fields are defined in "State and definitions" and "Trace contract for the Go replays"; "Interface to a larger system model" maps them to production observations and names omitted fields and effects.
The seven Go rows are separate comparison properties, with tests in the window's package (`model_replay_test.go`, `model_sequence_test.go`, `model_captail_test.go`, `model_carry_test.go`).
Their rows and the function censuses name the compared Go outputs; they establish no per-property safety, temporal, fairness or witness binding beyond those comparisons.

R8 turns off every hold that keeps a request out of the queue while the repository gives way. So the properties of those holds read a current post outside a give-way (`holdChecked`: `holdersReady`, `holdersHigher`, `holdersConflict`, `highestNeverHeld`, `stackNeverHoldsItself`, `queuedConflictNeverFree`, `capRespected`, `capByRank`). `entryRespectsCurrent` compares an entry with the definitions, which give way too. `windowNeverDequeues` holds during a give-way as well, and `giveWayOnlyPastReadGap` reads every current post.

The three holder properties below use `judgedFor`, which follows `evaluateHeadIn` under the sound rule.
A member keeps its own verdict when none at the head is ready, when it is queued, when its own stack, delivery rank or readiness fact is unread (`subjectUnread`), or while the repository cannot be judged as a whole (`wholeRepoKind`).
`judgedFor` returns that member in these cases, and the head's top ready requests otherwise.
This follows R8's unread-fact rule (`unreadMemberJudgedAtOwnRankTest`).

| Property and kind | Modeled observation | Production function or boundary | Assumptions |
| --- | --- | --- | --- |
| `entryRespectsCurrent` — hold | Sticky entry-time observation: a current passing posted verdict agrees with `evaluateHead` on the window's inputs | `Evaluate`; the merger's reading of the head's check run | Recorded facts equal the inputs; GitHub admission assumptions above |
| `holdersReady` — hold | Every named holder in every current post satisfies `ready` | `Ready`, `Evaluate` | Same complete facts and required-check set |
| `holdersHigher` — hold | Every named holder is an entry already in the merge queue (R25), or has an effective rank (its own, or one a ready upper layer lends it) strictly above every rank of a set that the verdict was judged at. That set is the run ranks of one of the head's top ready requests; or, where the member keeps its own verdict, those of the member's run (`judgedFor`); or, with no ready layer in that run, the effective ranks of one of its layers (`holderHigher`) | `compareEffective`, `Evaluate` | The issue's own board rank, then its creation order (`CREATED`), then its key, in one order across projects, with the `blocked_by` rule, are the inputs; every comparison reads the one rule `RANK_RULE` (`ctxFrom`), and priority orders nothing |
| `holdersConflict` — hold | Every named holder receives the directional conflict edge from a layer that the merge of the pull request the verdict was judged for lands: its own head outside a stack. That pull request is one of the head's top ready requests, or the member where it keeps its own verdict, as for `holdersHigher` (`judgedFor`) | `Needed`, `Evaluate`, conflict-worker answer boundary | Worker answers are correct for the base and heads; an answer does not depend on the layer below |
| `highestNeverHeld` — hold | A pull request that holds others and that no such pull request ranks strictly above by effective rank (`topIn`) has no conflict holder other than an entry already in the merge queue (R25) | `Ready`, `compareEffective`, `Evaluate` | Equal ranks are not strict precedence; a ready pull request on another trunk holds nobody |
| `queuedConflictNeverFree` — hold | No current posted verdict frees a request whose head conflicts with an entry already in the queue that lands on the default branch, or an entry whose trunk read failed (R8), while that entry stays queued. The stack and same-head exceptions apply, and the queued-stay exemption is per member, only where the member's judged top is itself queued (`queuedConflictIn`, `queuedConflictFreeIn`) | `Evaluate`, `Needed` (questions about each queue entry) | The conflict answer is the worker's at the base; the queue membership is GitHub's |
| `windowNeverDequeues` — hold | No window step removes a queue member except the initial tail operation after first enforcement and before entry, give-way or removal; it removes exactly the entries behind every built group (`windowExitAllowed`, from the before/after queues, whatever exit cause it records). Optional checks permit no tail removal | Evaluator posting boundary; `TailRemovals` and the role that dequeues its plan | GitHub and a person's removals stay external actions |
| `stackNeverHoldsItself` — hold | Every holder is outside the stack of a pull request that the verdict was judged for (R7): one of the head's top ready requests, or the member where it keeps its own verdict, as for `holdersHigher` (`judgedFor`). It is also (R7 version 19) a stack mate, by facts read now, of no open pull request at the head (`holderOutsideStacks`) | `Evaluate` steps 2 to 4, R6's shared verdict | `oneStack` reads a stack fact at both heads or a chain's reach; `stackMates` reads only a stack read at both heads or a valid run (`stackRunValid`) |
| `capRespected` — hold | Outside a give-way, no current post passes at a head where no request is queued while the queue holds as many entries as the cap (R26: no window step lets a request in). It reads the head's one check, not a member's kind, so a head the cap does not judge that shows a Free member and fails on another lets no one in | `admit`, `Evaluate`'s last rule | The queue's length is GitHub's membership, every entry counted; a head where a request is queued keeps its success for that stay and that entry counts already; a repository with no cap is not asked |
| `capByRank` — hold | Outside a give-way, no request is freed by the cap while a request ahead of it in the model's intended order of places, which every other rule frees, waits for the cap (R26). The order (`capAhead`): a head with a ready request first, then R1's total order of the heads' entries, effective rank and then own rank (`capEntryOf` supplies each source's effective/own pair; `entryAbove` compares the pairs), then the number, which orders two heads neither is above only where every head above the first is above the second too. The code compares effective rank and then own rank too, but records readiness time ("The queue cap and the read gap"). A lower layer freed with a run is checked at the place of a freed head whose run frees it (`capRunFrom`); a layer that waits for a lower layer not freed counts above no one (`capLands`). Every other rule is the definitions' verdict for the current facts (`evaluateHeadIn`, no cap); the property reads the posts, not the cap's walk or its order (`capIn`, `capOrder`, `capBefore`) | `admit`, `capOrder` | Two requests freed for two places may enter in either order; the model has no time of readiness, so the number stands for it; with no cap applied (`no-cap`) no one waits, and `capRespected` catches the overfill |
| `capApplicability` — hold | Every current optional post equals the verdict from all non-cap rules, computed without `capIn`; the independent window queue-transition monitor also forbids optional tail removal | `QueueCaps.Apply`, `ReadWindowTail`, `WindowReconcile.readRules` | `cap-while-optional` changes only evaluator input; the property reads neither its fault flag nor the cap walk |
| `giveWayOnlyPastReadGap` — hold | On a current post, a request gives way exactly while the repository is past the read gap and the request is not queued: no give-way before the gap, none from a partial failed read, no hold during it, and every hold again once a complete read comes back (R8) | `judge`'s give-way, `BuildSnapshot`, `GiveWayUnreadSince`, the reconcile's complete read | `READ_GAP` gaps stand for `GitHubReadBound` |
| `staleBecomesCurrent` — hold, temporal | The inputs eventually have a matching posted snapshot | Event intake, the reconcile passes and the evaluator | Finite environment and stated fairness |
| `holderEventuallyReleased` — hold, temporal | A later verdict stops naming holder 2 if it stays unready | `Ready`, `Evaluate`, evaluator and reconcile passes | Finite environment and stated fairness, including queue results |
| `readyReachesQueue` — hold, temporal | A request that stays ready and admissible cannot stay outside the queue forever | Merger's entry boundary | Finite environment and stated fairness |
| `topReachesQueue` — hold, temporal | The top ready request by effective rank, whose run GitHub would merge apart from the window's own check, reaches the queue (R6, spec version 15; R7) | `Evaluate` at a shared head and over a landing run; merger's entry boundary | Finite environment and stated fairness. Violated by the deadlocks restored by `no-inheritance` and `same-stack-alias-deadlock` |
| `staleWithoutEvaluator`, `staleWithoutReconcile`, `holderWithoutEvaluator`, `readyWithoutMerger`, `topWithoutMerger` — violate, temporal | The temporal hold's body with the one fair action it depends on removed ("Bounds and fairness"): each must be violated | The same functions as the temporal hold it controls | Finite environment; the remaining fairness |
| `noRace` — violate | Entry is checked against the inputs regardless of the posted snapshot | Gap between evaluator posting and merger entry | The accepted stale-post race is permitted |
| `noRaceInOneTransition` — hold | No race within one transition: the race's minimality | Gap between evaluator posting and merger entry | A transition counter that saturates at 3 |
| `noRaceInTwoTransitions` — violate | A race within two transitions: the race's length is two | Gap between evaluator posting and merger entry | The same counter |
| `someEntered` — witness | An actual entry transition occurred | Merger's entry boundary | Same admission abstraction |
| `someHeld` — witness | An evaluator posted a held member | `Evaluate`, posting pass | Same rank, readiness and conflict definitions |
| `someFreed` — witness | An evaluator stopped naming holders for a previously held member | `Evaluate`, posting pass | Same definitions and scheduled evaluation |
| `someLanded` — witness | A queue transition marked a request landed | External GitHub merge queue | A group may pass and merge |
| `someStackLanded` — witness | One merge landed a run of layers | External GitHub merge queue | A merge group may hold a whole run |
| `someStackHeld` — witness | An evaluator posted a held member whose merge lands more than one layer | `Evaluate` over a landing run | Same rank, readiness and conflict definitions |
| `someGaveWay` — witness | A head the window would otherwise hold gets the give-way success once the read gap has passed: its current post gives way and passes, and the definitions for the same facts read just now hold a request at it (R8) | `judge`'s give-way | The witness reads `evaluateHead` with the read age renewed |
| `verdictAgreesWithTheModel` — hold, Go | `TestVerdictAgreesWithTheModel`: `Evaluate` compares every posted verdict in each decoded state, counting only demonstrated rank-caused differences as known failures | `Evaluate`, `Ready`, `CompareRank`, `BuildSnapshot`, `GiveWayUnreadSince`, `QueueCaps.Apply` | In `model_replay_test.go`, with the pinned Quint, strict coverage minimums, per-check results and approval proofs, and no readiness refusals or full-conformance claim |
| `windowSequenceAgreesWithTheModel` — hold, Go | `TestWindowSequenceAgreesWithTheModel`: the harness drives the evaluator, the reconcile and the queue handling through each trace's actions in order | `Evaluator.Pass`, `WindowReconcile.Pass`, the harness's queue and GitHub fakes | In `model_sequence_test.go`. Needs PostgreSQL and the pinned Quint; fails, never skips, without them |
| `capturedTraceIsAcceptedByTheModel` — hold, Go | `TestCapturedTraceIsAcceptedByTheModel`: a trace captured from the harness's integration test is one the model accepts | The harness's recorded events | In `model_sequence_test.go`, with its module `testdata/captured_trace.qnt`. Needs PostgreSQL and the pinned Quint; fails, never skips, without them. It is strict and counts no known rank failure, so its run starts at `capturedStart` (`testdata/sequence_actions.qnt`): the model's start, but with #3 in #2's project at board place V, where every pair of the start has one order under the historical comparator control and the model's intended rank |
| `conflictOnlySampleTakesEveryNonOrderEvent` — hold, Go | `TestConflictOnlySampleTakesEveryNonOrderEvent`: the replay's sample of `step` reaches every remaining environment event and every action taken by the full sample | The replay's sampler | In `model_replay_test.go`, against the full model's sample of the same seed and bounds (`TestSampleTakesEveryEvent`). Needs the pinned Quint |
| `stackJoinAgreesWithTheModel` — hold, Go | `TestStackJoinAgreesWithTheModel`: replays `sharedHeadStackJoin`, a scripted module in which a shared head excludes a holder whose validated stack lands another pull request at that head, and then names that holder once a restack removes the join | `Needed`, `Evaluate`, `joinsStack`, `stackMates` | In `model_replay_test.go` and `testdata/shared_head_stack_join.qnt`: four model states, two required reach predicates, and the planted `code-stack-join-skipped` fault. The full verdict replay includes the same script. Needs the pinned Quint |
| `windowCapTailAndNeverReadAgreeWithTheModel` — hold, Go | `TestWindowCapTailAndNeverReadAgreeWithTheModel` compares real cap setting, recorded required-check reads, queue builds/results, tail-first dequeue mutations, checks, give-way and recovery | `Evaluator.Pass`, `WindowReconcile.Pass` and `Refresh`, `QueueCaps.Apply`, `ReadWindowTail`, `TailRemovals` | Seed 6540; the original three scripts and 16 traces × 20 steps stay, with `capTailOptionalGate` adding 20 scripted steps. It requires configured full optional queues with both a free head and a preserved conflict hold, later enforcement, actual tail-first dequeues and recovery with an available plan but no second trim. PostgreSQL and pinned Quint are required. Merge/eject effects, group checks, torn reads, stacks and cap-number changes remain outside |
| `windowCarryAgreesWithTheModel` — hold, Go | `TestWindowCarryAgreesWithTheModel`: replays eight carry scripts and eight sampled traces of 12 steps through the real intake, reconcile, evaluator and forward-merge worker. Scripts cover clean and conflict-resolving carry without a resolution read, older-head checks, a later clean merge, dismissals, a maker's review, an own commit and an own edit in a clean two-parent merge. It compares records, posted verdicts and the model's own readiness | `Evaluator.carry`, `ProveCarry`, `CarryLookups.Answer`, `proveApprovals`, `Ready`, `WindowReconcile`, and the real Git proofs (`Client.ForwardMerges`, `handler.forwardMerges`, `forwardBy`, `forwardAll`, `forward`, `repository.forwardMergeOnly`) | `model_carry_test.go` and `testdata/carry_*.qnt`, seed 6540. Required checks must pass at the current head. Raw standing reviews and separate maker metadata are compared; no model expectation comes from a Go proof or readiness result. The two required code faults have exact disagreement selectors at both depths. Needs PostgreSQL and the pinned Quint and fails without them. Conflict-pair answers remain model-backed; only carry proofs use the real Git worker. Base conflicts, queue caps, read ages, never-read repositories, moved bases, unread input facts, stacks, lost pushes and lost entries remain outside this replay. No execution result is claimed here |

`evaluateWith`, `reconcileWith` and `removeTail` each build the final next-state record of the step, and pass it through one pure monitor, `watched(pre, post, tailStep)`, before they assign it.
The monitor compares the queue before the step with the queue in that final record, whatever the fault fields say and whatever exit cause the record names, and it sets `badWindowExit` for a removal that `windowExitAllowed` does not allow.
Only `removeTail` passes `tailStep = true`.
GitHub's and a person's removals are environment actions and do not pass through it.
`State`, the literal starts and the bounds are unchanged.

### Record coverage and gaps

The function tables below classify the named `mergewindow` files ("Production function census"), every non-test `delivery/window_*.go` file ("Delivery window functions the replays drive"), and the conflict worker's non-test Go files ("Conflict worker functions the replays drive").
Other synchronous callees are named at their observation and effect boundaries in the interface, not counted in those function tables.

- `DeliveryRank`: production stores canonical `Ranked.Own` and `Ranked.Effective`; the cap and publication order compare effective rank and then own rank, while conflict holds compare effective rank alone.
  Each rank compares board bytes, creation time and key, with no priority or project term.
  `Priority *int` is carried for readers and represented by assigned values plus sentinel 5 in the model; it remains an input to the historical `CODE_RANK` control, not current ranking policy.
  Board strings and issue creation order use the finite carriers above.
  R19's `blocked_by` facts are `blocks` and `finished`, with the failed read `blocked-by`; `modelSnapshot` maps them, including issues of closed or landed requests, to raw status and `BlockedBy` facts for `deliveryrank.RankEach`.
  The live loader uses `deliveryrank.LoadEach` in its database snapshot and retains per-issue unread reasons; SQL loading, priority inheritance from a parent, visibility, and candidate/closure overflow are not model bindings.
  The model's issue universe is the instance's issues: an issue outside it, or one whose request relinked to another issue, lends nothing.
  The recorded replay API distinguishes an absent issue from an existing issue with unknown rank, status, creation or link facts; missing facts remain unread, not invented known values, and no registered model comparison calls that API.
- `PullRequest`: number, head, facts and checks head, head and base refs, draft, queue membership, the head's base conflict, approval commits, base-merge ancestry and resolution metadata, check results, stack membership and knowledge, rank, and unread facts are present.
  - Reviewer identities and multiple equivalent approvals are projected to a set of approved commits.
    The carry replay separately records reviews by its merges' linked author/committer in `makers`, outside the full model's state.
    A delivered maker review takes the same `W::approve` action as any other review and adds its commit to the model's approval set.
    The replay compares every raw standing review's identity and commit before comparing all approval commits with the model's set.
    Maker metadata separately checks which reviews came from the merge's linked author/committer.
  - Required-check names are projected to one representative check, whose result at the checks head is passed, failed, running or missing (root R2 at version 41).
    The replay maps the head's per-check results to `PassedChecks`, `FailedChecks` and `RunningChecks`.
    A missing result supplies no check name.
    Checks read at another head supply neither `ChecksHead` nor any check result, as the loader joins the record on the current head (`delivery/window_facts.go`).
    Requirements other than the window's beyond the stack base's rules are assumed met at queue admission.
  - A stack is its number and whether it was read, with the default branch as every trunk, and a refused stack read is the unread fact `stack`. The code's `StackPlace` is a number and a trunk, so equal stack numbers here are equal places. The code keeps a failed stack read as `StackKnown` with the earlier stack and `stack` in `Unread`, and `stackReadNow` in `window.go` reads that row as not read now. A replay maps it to `stackKnown = false` here.
  - The unread queue place is a gap: `UnreadQueue`, `QueueStay`, and the `QueueHead` that the queue rule's change adds, with its question about an entry's last-read queue head.

- The approval-check mode is a gap: the model has review mode alone.
  The deployment's approval check, `ApprovalCheck{Name, AppID}` in `approvalcheck.go`, is the name of a check run and the GitHub App whose run of it counts; `ParseApprovalCheck` reads it from the setting, and `Snapshot.ApprovalCheck` and `SnapshotInput.ApprovalCheck` carry it.
  A repository is in check mode while its required checks name that check (`ApprovalCheck.CheckMode`).
  In check mode `Ready` takes approval only from that App's run of the check at the head, concluded success (`PullRequest.ApprovalCheck`, an `ApprovalCheckRun` of `Head`, `AppID`, `ID`, `Conclusion` and `CompletedAt`; `checkApproval` in `ready.go`): reviews, their carry and their history supply nothing, and `requiredChecksRefusal` skips the check's name.
  An approval check not read at the head is the unread fact `approval_check` (`UnreadApprovalCheck` in `model.go`), which `checkApproval` answers as Unread.
  A run read at the head, whatever its App or conclusion, or the check unread, is check mode's approval evidence, which makes a pull request a subject (`checkEvidence`, `approvalEvidence` and `subject` in `window.go`).
  The model has no setting, run, unread fact or branch of this mode, and no Go replay of the model sets an approval check: their snapshots leave `ApprovalCheck` empty, which is review mode (`ApprovalCheck{}`, "Trace contract for the Go replays").

- `Snapshot`: one repository and the default branch `main` are fixed.
  The base SHA is a symbolic version, pull requests are the map above (their base-conflict and resolution facts included), and merge groups are explicit external queue state.
  `Facts.queueCap` is the configured setting; `Facts.windowRequired` gates its enforced value, as `QueueCaps.Apply` gates `Snapshot.QueueCap` on `RequiredChecks`. `readAge` and `everRead` represent complete-read age and presence.
  The code makes the whole repository unread only before its first complete read (`GitHub not read yet`) and past `GitHubReadBound` (`BuildSnapshot`, `GiveWayUnreadSince`), which the model holds as `everRead` and `readAge`.
  A reconcile that fails within the bound leaves `read_at` as the last complete read wrote it, since `WindowReconcile.repository` writes `merge_window_repositories` only after every step succeeded; a failed read marks the facts it covers unread (the queue places, on a failed queue read in `readQueue`), never the repository as a whole, as the model's `failedRead` does.
  These are not modeled: recorded queue-read shape (`Queue`, `QueueUnread`, `QueueReadAt`), arbitrary required-check names and rules-read failures, and repository discovery. The exact required-window gate is modeled.
- `ConflictKey` / `Answers`: the base and directional head pairs are represented. `Below`, the head of the layer under the change, is not: the model's answer for a layer does not depend on what lies below it, and a stack's questions read the same relation. Answers come from a finite catalog: the initial directional edges, no edges, or every pair of distinct heads. A pushed new head changes only its incident edges. The head's conflict with the base is a readiness input: GitHub's answer, which the code keeps as `PullRequest.Conflicting` at the head and the base it was read at (`delivery/window_facts.go`), and which the model keeps for the head alone, also across a change of base (`restack`). The verdict replay maps the model's fact as it is, so it does not compare that difference. How GitHub computes the answer is outside the model. Whether a forward merge resolved a conflict remains a code-side gap, as do computing pair answers with Git, squash construction, worker method versions, caches and transport.

- `PullRequestVerdict` / `Holder`: kind, request number, holder numbers, unread reasons, the cap's wait (`Wait`: the queue's length, its cap and how many wait above) and the lower layer waited for (`LowerLayer`) are represented.
  The kinds are `free`, `held`, `not-judged`, `queued`, `waits-for-cap`, `waits-for-layer` and `gives-way`.
  The production verdict records the conflicting landing-run layer in `Holder.Layer`, but the model's verdict records holder numbers alone.
  `codeView` compares distinct holder numbers, not their layers, files or multiplicity.
  `CapWait.Taken`, `CapWait.Given` and `CapWait.Needed` supply the rendered cap-wait summary text; they have no model fields and `codeView` does not compare them.
  `PullRequestVerdict.Line`, including a held line's named layer and file list, and the head's titles and summaries have no model fields (`window.go`, `PullRequestVerdict`, `Holder`, `HeadVerdict`).
  The census names the limited comparisons of parsed title kinds, holder numbers and readiness text; it claims no comparison of full rendered text.

- `HeadVerdict`: aggregation and the passing or failing conclusion are modeled. The base-conflict readiness rule is modeled, but its computation and the code's `ConflictsWithBase` diagnostic kind remain gaps; the model adds no verdict kind for it. `MergeGroup` success verdicts, titles, summaries, truncation and GitHub check-run identifiers are gaps. A shared head keeps separate member numbers, and a shared head with no queued member can fail.
- `Needed`: relevant pairs are read from the abstract answer relation. Worker-query batching and evaluation order are not checked against the Go query planner.
- GitHub's group results are chosen freely, not proved from CI execution. These are gaps: batch timers, minimum group sizes, rebuilding optimizations, actual Git trees, GitHub's removal of a request that stops meeting another requirement, and the special merge-group check run. `windowNeverDequeues` permits the one modeled tail removal when the cap first applies. It forbids other direct window removals, not GitHub's external removals.
- Every connection to production is a gap until its Go binding test exists. Passing model checks do not prove that the evaluator runs, that the reconcile timer fires, or that the GitHub adapter makes no dequeue call.

**What the Go replays bind to the window's code, and what stays not bound** (the implementation side, kept apart from the design checks above; no row below is a proof of the code beyond the states its replay compares).
The verdict-function and stack-join replays call pure `Evaluate` on model-derived snapshots; the sequence, cap-tail and carry replays drive the store and fake GitHub effects.
The table names each replay's code faults, with execution evidence kept in the archived results below:

| Production path | Replay | Code fault the replay catches |
| --- | --- | --- |
| The verdict function (`Needed`, `Evaluate`, `Ready`) on the model's posted facts | `TestVerdictAgreesWithTheModel` | `code-board-order-reversed`, `code-creation-key-swapped`, `code-approval-alone`, `code-base-conflict-ready` |
| The evaluator, the reconcile pass and the queue handling, step by step, and a captured trace | `TestWindowSequenceAgreesWithTheModel`, `TestCapturedTraceIsAcceptedByTheModel` | `code-reconcile-returns-before-read`, `code-window-dequeues` |
| `Evaluate`'s stack-join decision (`joinsStack`) | `TestStackJoinAgreesWithTheModel` | `code-stack-join-skipped` |
| The queue cap in a real pass (`QueueCaps.Apply`), the one tail removal (`ReadWindowTail`, `TailRemovals`, GitHub's dequeue mutation) and the never-read give-way (`GiveWayUnreadSince`) | `TestWindowCapTailAndNeverReadAgreeWithTheModel` | `code-tail-removes-building`, `code-tail-ignores-cap`, `code-cap-not-applied`, `code-never-read-no-give-way` |
| Approval carry across clean and conflict-resolving base merges (`Evaluator.carry`, `ProveCarry`, `CarryLookups.Answer`), and refusal across own commits, with real Git proofs | `TestWindowCarryAgreesWithTheModel` | `code-withhold-resolving-base-carry`, `code-carry-across-own-commit` |

Production `Evaluate` is the stack-join producer.
`TestStackJoinAgreesWithTheModel` binds that producer's decision on the replay's model-derived snapshots, with `code-stack-join-skipped` changing the production join decision.
Reading the stack facts supplied to that producer is a separate observation boundary.
The reconcile's `stack{number baseRefName}` field and the intake's `stack_read` envelope fields write `StackNumber`, `StackBaseRef`, `StackHead` and `StackBase` (`WindowFacts` in `delivery/window_facts.go`).
`windowPullRequest` makes `PullRequest.StackKnown` true only where `StackHead` and `StackBase` are the head row's head and base and the number and the trunk are both present or both absent, and makes `PullRequest.Stack` that number and trunk (`delivery/window_snapshot.go`).
`stackMates` and `stackRun` also use the chain built from `HeadRef` and `BaseRef` (`walk` in `window.go`); the loader's `windowLayers` chooses the branch's layer, and `windowPullRequest` keeps a `HeadRef` only for that `SelectedLayer` (`delivery/window_facts.go`, `delivery/window_snapshot.go`).
Go tests of that read, none of them a model replay: `TestWindowReconcileReadsAStackItsEventsMissed` and `TestAnIncompleteStackMarksOnlyItsStackUnread` (`delivery/window_reconcile_test.go`) compare the stored stack fields after a reconcile pass, and that a refused or incomplete stack field marks the stack unread and writes no stack.
`TestARetargetNoEventReachedRepairsTheHeadRow` (`delivery/window_head_repair_test.go`) is an ordinary Go integration test of a missed retarget where the facts' `stack_base` differs from the head row's `base_ref`.
It compares the repaired head row and resulting evaluator verdicts, not model values.
The intake-based subtests of `TestStackJudgedByWhatItLands` (`mergewindow/window_test.go`) deliver stacks through `Harness.Stack` and compare the evaluator's posted check runs with test-written expectations, not the model.
Its pure-verdict subtests instead call `Evaluate` on snapshots built in the test.
The sequence replay compares each loaded record's `StackKnown` and `Stack` with the model's records (`comparePull` in `model_sequence_test.go`), but only for requests in no stack, since no real-effect replay builds a stack ("Stack-fact reads and publication beyond the join producer" below).

Not bound, and so no implementation proof:

- **Base-merge carry execution.**
  The carry comparison requires clean and conflict-resolving base merges to carry without a resolution read and rejects both forms of own commit.
  Each native carry part requires its own complete unpatched comparison before both replacement code faults.
  Registration and source assertions alone establish no executed baseline or fault detection.

- **Stack-fact reads and publication beyond the join producer.**
  The producer binding above compares `Needed` and production `Evaluate` through `replayModelScenario`, `replayModelVerdicts` and `codeEvaluation` (`model_replay_test.go`); it does not drive intake, reconcile or publication effects.
  No real-effect replay builds a stack: `take` in `testdata/sequence_actions.qnt` has no `restack`, `startable` in `model_sequence_test.go` refuses a starting stack, the cap-tail replay uses that same `startable`, and the carry replay's `carryScoped` refuses stacks.
  No model comparison covers `windowPullRequest`'s head mismatch (`StackHead != HeadSHA`), base mismatch (`StackBase != BaseRef`), or one-sided presence of `StackNumber` and `StackBaseRef`; the ordinary stack-read and retarget tests above establish no model binding for those cases.
  Those stack-fact reads and the publication of a check after reading a nonempty stack remain outside the model comparison; they do not remove the binding of the production join decision.

- **Retry after a failed conflict-worker answer.**
  `evaluationFacts` in `merge_window.qnt` removes the unread-conflict observations in the posted facts before the next evaluation, so the model states recovery from a previously failed answer.
  No real-effect model replay exercises that retry: `windowDriver.answered` rejects unread conflicts, `startable` rejects a starting failed conflict answer, and `take` has no `failedRead` (`model_sequence_test.go`, `testdata/sequence_actions.qnt`); the cap-tail replay uses that same start and action boundary, and the carry replay's `carryScoped` refuses unread conflicts.
  The pure verdict replay can supply unread answers directly (`modelAnswers` in `model_replay_test.go`), but it does not call `Evaluator.ask` or compare a worker retry.


- **Draft and explicit unread-state inputs.**
  The code's `subject` includes a queued draft, and `Ready` returns its queued basis before reading `Draft`; an unqueued draft is refused (`window.go`, `subject`; `ready.go`, `Ready`).
  The model never reaches a draft (`initialPR`, `subject`; `merge_window_deep.qnt`, `prTyped`) and `readiness` has no draft-refusal branch.
  Its environment also has no `state` kind of failed read, so the explicit `UnreadState` input read by `approvalReadiness` is not bound ("State and definitions").

- **The loader's subject filter.**
  `readWindow` in `delivery/window_facts.go` loads subjects selected by `windowSubject` and the open layers their chains reach, not every open head row.
  The model has no loader: `Facts.prs` contains every request of `PRS`, so on this selection axis its reachable inputs are a superset of the loader's.
  The pure replay's `modelSnapshot` maps every open model request and does not apply `windowSubject` (`model_replay_test.go`), so it does not bind exclusions by this filter.

- **Other Git histories.** The carry replay builds two-parent base merges and own commits. Octopus merges, unknown base heads and missing worker proofs remain outside it. `TestApprovalCarry` and the conflict worker's own tests cover additional histories; those tests are not model conformance evidence.
- **Which role calls the tail plan, and when.** The cap-tail replay supplies the moment the plan is read; it does not prove that a production role reads it once, or at the right time.
- **Merge and eject effects, and merge-group check verdicts**: the queue's build and result states are compared, but the check a group posts is not.
- **Failed, torn or hidden queue reads and unknown queue states**: the new replays' vocabulary has none, and the sequence replay forbids every dequeue it does not drive.
- **Cap admission and give-way with stacks, shared heads or equal ranks**, and changing or removing a configured cap: the cap-tail fixtures use distinct ranks and one cap setting. The optional-gate script does bind a conflict/queued-entry hold during optional and enforced phases.
- **The conflict-pair computation**: the carry replay's answers come from the model-backed stand-in, and only the forward-merge proofs use the real Git worker. The sequence replay's worker also uses no Git.
- **Full check summary text, truncation and the moving numbers of a cap wait**: the sequence replay compares posted conclusions, title kinds and holders, and the carry replay also parses each member's readiness basis from its summary line (`lineBasis`, `compareReadiness` in `model_carry_test.go`); neither compares the full rendered summary.
- **Base conflicts, lost pushes, moved bases and unread facts in the carry replay**: its decoder refuses them.
- **Property predicates**: the replays never read a post's staleness or a give-way's vacuity conditions, which have no counterpart in the code.
- **Rank order**: historical known rank failures remain counted apart and never as agreement. Current `CompareRank` uses the canonical effective/own order; `rankProbe` closes the historical allowance on its creation/key conditions ("Trace contract for the Go replays"). This adds no coverage beyond the compared states.

- **A head held when every tied top is held, apart from one held when any is.**
  `judgeHead` in `window.go` and the model's `evaluateHeadFrom` hold a head of tied top requests only when every top is held ("State and definitions").
  No replay state tells the two readings apart: `tiedTopsAtSharedHead` holds both of its tops (`modelScenario` in `model_replay_test.go`).

- **A facts head other than the head.**
  `Ready` answers Unread `state` where `FactsHead` differs from `Head` before it reads `Conflicting` (`approvalReadiness` in `ready.go`), while the model's `readiness` reads `baseConflict` first.
  No model action writes a `factsHead` other than the `head`, since `push` writes both to the new head, so no replay state reaches the case and that order is not compared ("Trace contract for the Go replays"; the comment on `modelScenario` in `model_replay_test.go`).

- **Unread approval carry and an unknown base head.**
  No replay supplies missing proof evidence and expects the unread result `the approval carry of #N` (`carryUnread` in `evaluator.go`).
  The carry replay's decoder refuses unread input facts and stacks, and its readiness comparison accepts only `checks` as an expected unread fact (`carryScoped`, `compareReadiness` in `model_carry_test.go`).
  Calling `carryUnread` while `proveApprovals` sets up a proof does not compare its unread outcome.
  `proveBaseUnknown`, which judges approval where the head of its base branch is unknown, is outside the model and is reached by no replay of the model.

Events and the reconcile are coarser than the code in these ways. Each names the property it weakens:

- **Delivery delay.** A delivered event is recorded in the step that makes it, and its delay appears as the evaluator's lag. A reconcile read that began before a newer event's write is not modeled, so the code's guard against it (plan-window Decision 22, `updated_at`) is not checked. This weakens `staleBecomesCurrent`, which assumes a reconcile never undoes a newer event. No safety property reads a non-current post, so none is weakened.
- **One reconcile.** The window reconcile and the delivery head pass are one atomic action that reads every fact and clears every unread entry. In the code they run separately, and the CI record can lag by several CI-reconcile passes. GitHub's search index can trail an approval, and Dispatch's webhook redelivery sweep repairs some losses sooner. So only `readinessTest`, not an action, reaches the transient `factsHead != head` between the two passes. This weakens `staleBecomesCurrent` and `holderEventuallyReleased`, which assume the reconcile eventually reads every fact.
- **A merge's events.** One loss drops all of a merge's events together: each landed request's close, the push to main and the dequeues. A single lost close beside a delivered push to main is not reached. This weakens no property, since each is a lost event that the reconcile repairs.
- **Answers at an old base.** After a lost push to main, the worker answers at the base that Dispatch holds. For a head pushed meanwhile, the model keeps that old base's answers, where the code's worker computes them. Answers are chosen freely anyway (the conflict-computation gap above), so no property is weakened beyond that gap.
- **The evaluator's own 5-minute pass** (plan-window:381) is the evaluation that each reconcile schedules, not a separate action.

#### Production function census

Each row is one `func` declaration of `rank.go`, `ready.go`, `window.go`, `evaluator.go`, `evaluator_state.go`, `queuecap.go`, `tail.go`, `snapshot.go`, `approvalcheck.go`, `carryproof.go` and `checkrun.go` in `packages/envoy/internal/dispatch/mergewindow`, in file order.
The separate `mergewindow/cancel/` package implements `DISPATCH_MERGE_GROUP_CANCELS`, apart from the merge window: either feature runs without the other.
It is excluded from this census.
Each row's class is one of three.
Modeled: a definition of `merge_window.qnt` states the same rule, and the replay named beside it compares the code with that definition.
Replayed: no Quint definition states it, and a Go replay calls it, directly or through `Evaluate` or `Evaluator.Pass`, and compares a result that depends on it with the model.
A call alone establishes no replayed decision: the last column names the compared result, and no row claims that a replay reaches every branch.
Outside the model: no Quint definition states it, and no replay compares its own decisions, although a replay may call it.
A class names a definition, a call path and a comparison, not a result: no replay named here binds anything before its run passes ("Results at this revision"), and every path of "Not bound, and so no implementation proof" stays not bound.

`CarryQuestions` and `carryQuestions` in `carryproof.go` share the live evaluator's ordered, deduplicated carry-query selection for a known base (`BaseSHA != ""`), before memo lookup, including eligibility and each layer's own base; with an empty `BaseSHA`, `CarryQuestions` returns nil while `Evaluator.carry` still calls `carryQuestions` (differing only in the pass's logged counts).
No registered model comparison checks that exact question set or its per-layer selection; `CarryQuestions` stays outside the model, while `carryQuestions` is Replayed through `Evaluator.carry` on the same basis as `approvalPairs`.
The public `mergewindowreplay` preparation and evaluation API reuses this planner, `ProveCarry` and `ConflictKeyOf`, but no registered model comparison calls that API.
Its explicitly local Git executor and the conflict worker's direct batch and temporary read-only-origin APIs are also outside the model; their behavior tests do not establish model conformance or recorded-history coverage.

| File | Function | Class | Where |
| --- | --- | --- | --- |
| `rank.go` | `CompareRank` | Modeled | `capBefore` under `RANK_RULE` compares effective rank and then own rank, each by `compareRankIn`; `TestVerdictAgreesWithTheModel` compares resulting verdicts and admission kinds through `Evaluate`; equal-creation key fallback is checked by `rankProbe`, not a model state |
| `rank.go` | `compareEffective` | Modeled | `counts` and `ranksAbove` under `RANK_RULE`, after `effectiveRanksWith`: holds compare effective ranks alone, so shared effective rank establishes no hold; `TestVerdictAgreesWithTheModel` compares member kinds, holders and unread facts through `compareJudged` |
| `rank.go` | `compareBy` | Modeled | `compareRankIn`'s no-issue cases under `RANK_RULE`, used with effective-only `counts` and `ranksAbove` or the total order of `capBefore`; `TestVerdictAgreesWithTheModel`, through `Evaluate`, compares resulting verdicts and admission kinds in `compareJudged` and `compareAdmissions`; enum translation has no separate observation |
| `rank.go` | `postOrder` | Outside the model | publication order (`HeadVerdict.Rank`, "The queue cap and the read gap") |
| `ready.go` | `queuePlaceUnread` | Outside the model | the unread queue place (`UnreadQueue`, `QueueHead`; `PullRequest` in "Record coverage and gaps") |
| `ready.go` | `queuedAndRead` | Modeled | `readiness` (a queued request is ready); the unread place is a gap; `TestVerdictAgreesWithTheModel` |
| `ready.go` | `Ready` | Modeled | `readiness` for reachable non-draft requests; draft refusal and the unread queue place are gaps ("Not bound"); `TestVerdictAgreesWithTheModel` through `Evaluate` |
| `ready.go` | `approvalReadiness` | Modeled | `readiness` for head mismatch, base conflict, review approval and checks; the explicit `UnreadState` disjunct, check mode and the order of head mismatch versus base conflict are gaps ("Not bound"); `TestVerdictAgreesWithTheModel` |
| `ready.go` | `reviewApproval` | Modeled | `readiness` (unread `reviews`; an approval at the head or in `carriedFrom`, including resolution metadata); `TestVerdictAgreesWithTheModel` |
| `ready.go` | `checkApproval` | Outside the model | check mode (the approval-check mode gap in "Record coverage and gaps") |
| `ready.go` | `requiredChecksRefusal` | Modeled | `checksPassed` and `checkResult` over `REQUIRED`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `ConflictKeyOf` | Replayed | `TestVerdictAgreesWithTheModel` and `TestStackJoinAgreesWithTheModel`, through `window.questions` (`Needed` and `Evaluate`): maps `(base, Question)` to `ConflictKey`; `Evaluator.ask` calls it too |
| `window.go` | `answered` | Modeled | `judgeRun` (an answer in `conflicts`, or failed in `unreadConflicts`); the answer `change_conflicts_base` is a gap; `TestVerdictAgreesWithTheModel` |
| `window.go` | `newWindow` | Modeled | `ctxWith` (`chainsOf`, `effectiveRanksWith`) and each request's `readiness`; `TestVerdictAgreesWithTheModel` through `Evaluate` and `Needed` |
| `window.go` | `layersByHeadRef` | Modeled | `layerOn` (the one open request on a branch, none where two are); `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.lend` | Modeled | `lendersOf`, `effectiveRanksWith`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.stackLending` | Outside the model | projects eligible ready upper-layer sources into raw issue, pull-request and current stack identities, requiring known ranks and different issues; neither these derived links nor their persistence are compared by a model replay, unlike `window.lend`'s effect on verdict ranks |
| `window.go` | `window.stackRun` | Modeled | `stackRunValid`; `TestStackJoinAgreesWithTheModel` |
| `window.go` | `stackReadNow` | Modeled | `stackKnown`, which `unreadIn` clears on a failed stack read and `trunkKnown` reads; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.nativeStack` | Modeled | `oneStack` and `stackMates` (a stack read at both heads); `TestStackJoinAgreesWithTheModel` |
| `window.go` | `trunkOf` | Modeled | `trunkOf`, `trunkKnown`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.walk` | Modeled | `chainOf`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.subject` | Modeled | `subject` for reachable non-draft requests in review mode: open, queued or approved at some commit or with unread reviews, and landing on `TRUNK` or a trunk not read; the code also admits queued drafts, which the model never reaches, and check mode's evidence stays a gap ("Not bound"); `TestVerdictAgreesWithTheModel` compares subject members through `Evaluate` |
| `window.go` | `window.approvalEvidence` | Modeled | the approval and unread-review terms of `subject` and `mayHold` in review mode; queue place is the separate alternative; check mode's evidence stays a gap; `TestVerdictAgreesWithTheModel` compares the resulting subject members and unread verdicts |
| `window.go` | `checkEvidence` | Outside the model | check mode (the approval-check mode gap) |
| `window.go` | `window.mayLandOnDefault` | Modeled | `subject` (a trunk not read, or `TRUNK`); `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.queued` | Modeled | `queued`, as `readiness` and `queueHolds` read it; the unread place is a gap; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.holder` | Modeled | `holds`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.unread` | Modeled | `unreadHolder`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.queueHolder` | Modeled | `queueHolds`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.queueUnread` | Modeled | `unreadHolder` for a queued request on a trunk not read (`judgeRun`); the unread place is a gap; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.queueEntry` | Modeled | `judgeRun` (a queued request asked about at any rank); `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.stateUnread` | Modeled | `unreadHolder` (the unread fact `state` in `judgeRun`); `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.sameStack` | Modeled | `oneStack`, `sameStack`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.joinsStack` | Modeled | `judgeIn` (`excluded`, a stack mate of another open request at the head); `TestStackJoinAgreesWithTheModel` |
| `window.go` | `window.stackMates` | Modeled | `stackMates`; `TestStackJoinAgreesWithTheModel` |
| `window.go` | `counts` | Modeled | `counts`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.canHold` | Modeled | the confirmed-holder condition in `judgeRun` (`queueHolds`, `holds` and `ranksAbove`); an unread older queue head remains a gap; `TestVerdictAgreesWithTheModel` through `Evaluate` |
| `window.go` | `window.ownUnread` | Modeled | `ownUnread` (the subject's own rank or readiness is unread); `TestVerdictAgreesWithTheModel` through `Evaluate` |
| `window.go` | `window.ask` | Modeled | `judgeRun` (the requests it asks about); `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.askQueueHead` | Outside the model | the question about a last-read `QueueHead` (the unread queue place gap) |
| `window.go` | `window.questions` | Modeled | `judgeRun` over the run's layers; `Below` is a gap ("Stacks"); `TestVerdictAgreesWithTheModel` through `Needed` |
| `window.go` | `window.runRanks` | Modeled | `runRanksIn`, and `judgeIn`'s own ranks where no layer is ready; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.countsAgainstRun` | Modeled | `countsAgainst`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.outranks` | Modeled | `ranksAbove`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.ranksAbove` | Modeled | `ranksAbove`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.addUnreadRanks` | Modeled | `unreadRanks`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `Needed` | Replayed | `TestVerdictAgreesWithTheModel` and `TestStackJoinAgreesWithTheModel`: `modelAnswers` supplies answers only for these questions, then `compareJudged` compares head conclusions, member kinds, holders and unread facts after `Evaluate`; batching and question order stay gaps (`Needed` in "Record coverage and gaps") |
| `window.go` | `MovableQuestions` | Outside the model | strict recorded-history question selection; no Quint definition or registered model comparison checks that selection |
| `window.go` | `window.needed` | Replayed | `TestVerdictAgreesWithTheModel` and `TestStackJoinAgreesWithTheModel`, through `Needed`: `compareJudged` compares the verdicts computed from the questions' supplied answers; batching and question order stay gaps |
| `window.go` | `window.planQuestions` | Replayed | its complete mode through `Needed` in `TestVerdictAgreesWithTheModel` and `TestStackJoinAgreesWithTheModel`: compared verdicts depend on the supplied answers; its strict movable mode and question order remain outside the model |
| `window.go` | `facts.add` | Modeled | the unread set of `judgeRun` (the code keeps the order found, the model a set); `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.judge` | Modeled | `judgeIn`, `judgeRun`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `score` | Modeled | `verdictScore`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `Evaluate` | Modeled | `verdictsIn` (`evaluateHead`); `TestVerdictAgreesWithTheModel` and `TestStackJoinAgreesWithTheModel` call it |
| `window.go` | `window.evaluate` | Modeled | `verdictsIn`; the merge groups' heads are a gap; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.judgeHead` | Modeled | `evaluateHeadFrom`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.render` | Modeled | `evaluateHeadFrom` (`passes`); titles, summaries and lines are gaps; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.tops` | Modeled | `topsIn`; `TestVerdictAgreesWithTheModel` |
| `window.go` | `window.postRank` | Outside the model | publication order (`HeadVerdict.Rank`, "The queue cap and the read gap") |
| `evaluator.go` | `Evaluator.clock` | Outside the model | clock: the model counts read gaps and no time |
| `evaluator.go` | `Evaluator.log` | Outside the model | logging |
| `evaluator.go` | `Run` | Outside the model | the lease and wake loop; the model assumes weak fairness of `evaluate` instead ("Bounds and fairness"), and no replay calls it |
| `evaluator.go` | `Evaluator.Pass` | Modeled | `evaluateWith` (the action `evaluate`); `TestWindowSequenceAgreesWithTheModel`, `TestWindowCapTailAndNeverReadAgreeWithTheModel` and `TestWindowCarryAgreesWithTheModel` call it through the harness |
| `evaluator.go` | `Evaluator.pass` | Modeled | `evaluateWith`, for the one repository the model has; the same replays, through `Evaluator.Pass` |
| `evaluator.go` | `sooner` | Outside the model | clock: the time of the next pass |
| `evaluator.go` | `admissionLog` | Outside the model | logging of the admission list |
| `evaluator.go` | `Evaluator.snapshot` | Modeled | `evaluationFacts` with configured `queueCap` and recorded `windowRequired`; `TestWindowCapTailAndNeverReadAgreeWithTheModel` (`code-cap-not-applied`) |
| `evaluator.go` | `member.logPass` | Outside the model | logging |
| `evaluator.go` | `member.logIfCalled` | Outside the model | logging |
| `evaluator.go` | `Evaluator.boundMintFailure` | Outside the model | token minting ("Installation and check token" in the interface table) |
| `evaluator.go` | `Evaluator.installations` | Outside the model | installation grouping ("Installation and check token") |
| `evaluator.go` | `Evaluator.mintCheckToken` | Outside the model | token minting ("Installation and check token") |
| `evaluator.go` | `publication.stop` | Outside the model | a refused post ends a repository's posting; partial write failures are not modeled ("The window's inputs, Dispatch's records and a lost event") |
| `evaluator.go` | `publication.deferSuccesses` | Outside the model | defers ordinary non-failure creates and patches, while failures and merge-group acknowledgements remain eligible ("Installation and check token") |
| `evaluator.go` | `Evaluator.classify` | Replayed | `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `compareCapTail` compares each head's posted conclusion and title kind before, at and past the never-read give-way bound (`code-never-read-no-give-way`); fingerprints and retry times are outside ("Publication and pass records") |
| `evaluator.go` | `Evaluator.judge` | Modeled | `evaluateWith` (one repository's verdicts and posts); `TestWindowSequenceAgreesWithTheModel` |
| `evaluator.go` | `Evaluator.end` | Outside the model | pass records and their pruning ("Publication and pass records") |
| `evaluator.go` | `Evaluator.logMintFailure` | Outside the model | logging |
| `evaluator.go` | `Evaluator.noChecksWrite` | Outside the model | logging of a missing permission to write checks |
| `evaluator.go` | `fingerprintOf` | Outside the model | input fingerprints ("Publication and pass records") |
| `evaluator.go` | `queueStays` | Outside the model | the queue stay (the unread queue place gap) |
| `evaluator.go` | `needsCarry` | Modeled | `readiness` (the queued and base-conflict rows come before the carry); `TestWindowCarryAgreesWithTheModel` |
| `evaluator.go` | `approvalPairs` | Replayed | `TestWindowCarryAgreesWithTheModel`: the real worker answers these base-merge questions, and `compareReadiness` compares carry across clean and conflict-resolving merges and refusal across own commits; no query-list comparison is claimed |
| `evaluator.go` | `baseHeads` | Replayed | `TestWindowCarryAgreesWithTheModel`: `compareReadiness` compares approval carried across merges of the default branch using proofs asked at that branch's head; stacks and unknown base heads are outside that replay |
| `evaluator.go` | `Evaluator.carry` | Replayed | `TestWindowCarryAgreesWithTheModel`: `compareReadiness` compares head-approved, carried and refused readiness derived through `ProveCarry` (queued pull requests bypass the carry proof) |
| `evaluator.go` | `proveApprovals` | Modeled | `readiness` carries approvals in `carriedFrom`; `TestWindowCarryAgreesWithTheModel` binds clean and resolving base merges and own-commit refusals to real Git proofs |
| `evaluator.go` | `proveBaseUnknown` | Outside the model | no replay reaches an unknown base head, and the model carries no approval by base branch ("Not bound": unread approval carry and an unknown base head) |
| `evaluator.go` | `carryUnread` | Outside the model | no replay expects `the approval carry of #N` after missing proof evidence, and the model has no unread-carry fact ("Not bound": unread approval carry and an unknown base head) |
| `evaluator.go` | `Evaluator.ask` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareSequencePosts` compares the kinds, holders and conclusions derived from the stand-in's successful worker answers; the code reuses successful and stale-stack answers at the same base (`Evaluator.memo`); `evaluationFacts` models failed-answer recovery, but no real-effect model replay exercises that retry ("Not bound") |
| `evaluator.go` | `Evaluator.published` | Outside the model | `Snapshot.Published` ("The queue cap and the read gap") |
| `evaluator.go` | `HeadVerdict.mergeGroup` | Outside the model | identifies merge-group verdicts for publication deferral, ordering and logging (the merge-group check verdict gap) |
| `evaluator.go` | `publication.groupPosition` | Outside the model | caches each merge group's first positive queue position for publication ordering and logging |
| `evaluator.go` | `failureFirst` | Outside the model | publication order |
| `evaluator.go` | `falseFirst` | Outside the model | publication order |
| `evaluator.go` | `planPosts` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareSequencePosts` compares each head's latest check conclusion, title kind and holders; `TestWindowCarryAgreesWithTheModel` also compares changed readiness text under an unchanged title; kept runs and failed publication observations stay gaps |
| `evaluator.go` | `publication.logPlan` | Outside the model | logs computed verdicts and their publication plans before posting |
| `evaluator.go` | `Evaluator.plan` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareSequencePosts` compares the latest check conclusions, title kinds and holders produced by its plan; unresolved publication observation stays outside ("Publication and pass records") |
| `evaluator.go` | `comparePosts` | Outside the model | publication order |
| `evaluator.go` | `installationOrder` | Outside the model | publication order |
| `evaluator.go` | `Evaluator.publish` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareSequencePosts` compares the latest created check's conclusion, title kind and holders at each model head; publication order and rate bounds stay outside |
| `evaluator.go` | `Evaluator.patch` | Replayed | `TestWindowCarryAgreesWithTheModel`: `compareReadiness` compares changed readiness basis text while the free title stays the same in `cleanMergeCarriesApproval`; patch ordering, cap-wait refresh policy and full summary text stay outside ("Not bound") |
| `evaluator.go` | `Evaluator.renew` | Outside the model | token minting ("Installation and check token") |
| `evaluator.go` | `Evaluator.post` | Replayed | `TestWindowSequenceAgreesWithTheModel` and `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `compareSequencePosts` and `compareCapTail` compare the resulting latest check's conclusion, title kind and holders; publication timing stays outside |
| `evaluator.go` | `summarySHA` | Outside the model | publication records ("Publication and pass records") |
| `evaluator.go` | `Evaluator.readVerdicts` | Outside the model | publication records ("Publication and pass records") |
| `evaluator_state.go` | `passRetryAfter` | Outside the model | clock and incomplete-pass retry delays ("Publication and pass records") |
| `evaluator_state.go` | `Evaluator.readPass` | Replayed | `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `capTailClock` anchors time to stored `watched_at`, and `compareCapTail` compares the posted kind and conclusion at and past the never-read bound; fingerprints, retry state and observation flags stay outside ("Publication and pass records") |
| `evaluator_state.go` | `Evaluator.recordMintRetry` | Outside the model | durable token-mint cooldown, separate from publication retry ("Installation and check token") |
| `evaluator_state.go` | `Evaluator.beginGiveWayMint` | Outside the model | durable marker for the unread gap's fresh token-mint attempt ("Installation and check token") |
| `evaluator_state.go` | `Evaluator.finishPass` | Outside the model | completed-input and retry records, with derived stack-lending replacement in the completed-pass transaction; replays compare posts, not these records, ledger rows or returned due times ("Publication and pass records") |
| `evaluator_state.go` | `storeStackLending` | Outside the model | replaces the repository's derived lending rows in the transaction that completes a pass; a complete empty pass clears them, while failed or incomplete passes retain the last rows; no model state or replay compares this ledger, its completion time or rollback |
| `evaluator_state.go` | `Evaluator.reservePost` | Outside the model | rolling installation write budgets and durable attempt reservations, including the smaller cap-wait patch budget; no replay compares budget exhaustion ("Check-run effects") |
| `evaluator_state.go` | `Evaluator.cachedRepoToken` | Outside the model | token cache and expiry ("Installation and check token") |
| `evaluator_state.go` | `Evaluator.repoToken` | Outside the model | cached versus freshly minted token ("Installation and check token") |
| `evaluator_state.go` | `Evaluator.memo` | Outside the model | worker-answer reuse and reset on a changed base; replays compare verdicts, not cache reuse ("Conflict-worker observations") |
| `evaluator_state.go` | `staleStack` | Outside the model | the worker's deterministic stale-stack error, which no replay supplies ("Conflict-worker observations") |
| `evaluator_state.go` | `publicationLease.Acquire` | Outside the model | publication lease acquisition and its connection ("Publication and pass records") |
| `evaluator_state.go` | `beginPublication` | Outside the model | unresolved intent and invalidation of the preceding run's confirmation before HTTP ("Publication and pass records") |
| `evaluator_state.go` | `refusePublication` | Outside the model | refused-write intent and restored confirmation ("Publication and pass records") |
| `evaluator_state.go` | `confirmPublication` | Outside the model | durable run identity, summary hash, confirmation and intent completion ("Publication and pass records") |
| `evaluator_state.go` | `Evaluator.publicationReceipt` | Outside the model | a lost session's receipt and observation wake, without replacing a successor's verdict ("Publication and pass records") |
| `evaluator_state.go` | `publicationReadBudget.take` | Outside the model | shared publication-observation request budget ("Publication and pass records") |
| `evaluator_state.go` | `Evaluator.observePublications` | Outside the model | unresolved-write observation, deferral, invalidation and receipt retirement ("Publication and pass records") |
| `evaluator_state.go` | `allUnread` | Outside the model | heads whose publication observation is unread ("Publication and pass records") |
| `evaluator_state.go` | `publicationRun.matches` | Outside the model | observed run identity: positive id, check name, head and App ("Publication and pass records") |
| `evaluator_state.go` | `Evaluator.latestPublication` | Outside the model | completion-filtered latest run and bounded history, with ids used only to detect uncertainty ("Publication and pass records") |
| `evaluator_state.go` | `Evaluator.publicationPage` | Outside the model | paged publication-history decoding, completeness and identity checks ("Publication and pass records") |
| `evaluator_state.go` | `Evaluator.readPublicationPage` | Outside the model | budgeted HTTP reads and publication-response size and status bounds ("Publication and pass records") |
| `queuecap.go` | `ParseQueueCaps` | Outside the model | parsing of configuration; the cap-tail replay's harness calls it (`Harness.ConfigureQueueCap`), and `configureCap` stands for the setting |
| `queuecap.go` | `QueueCaps.Apply` | Modeled | `enforcedCap`, `configureCap`, `changeWindowRequired`; both verdict and cap-tail replays project and compare the required-window gate |
| `queuecap.go` | `window.candidate` | Modeled | `capCandidate`, `capLayersAt`, `capBelow`; `TestWindowCapTailAndNeverReadAgreeWithTheModel` |
| `queuecap.go` | `window.onItsWayIn` | Outside the model | a queue move that waits for a read ("The queue cap and the read gap") |
| `queuecap.go` | `window.keptAsRecorded` | Outside the model | a run kept as published ("The queue cap and the read gap") |
| `queuecap.go` | `window.kept` | Outside the model | a run kept as published ("The queue cap and the read gap") |
| `queuecap.go` | `window.recorded` | Outside the model | the recorded queue ("The queue cap and the read gap") |
| `queuecap.go` | `headKind` | Replayed | `TestVerdictAgreesWithTheModel`: `compareAdmissions` compares the number, head and kind of each entry, including an alias at a queued head; the kept-run decision stays a gap |
| `queuecap.go` | `window.admit` | Modeled | `capIn`; `TestVerdictAgreesWithTheModel` and `TestWindowCapTailAndNeverReadAgreeWithTheModel` |
| `queuecap.go` | `window.blocked` | Modeled | `capBlocked`; `TestVerdictAgreesWithTheModel` |
| `queuecap.go` | `window.wait` | Modeled | `capIn` (`waits-for-cap` with its wait); `TestWindowCapTailAndNeverReadAgreeWithTheModel` |
| `queuecap.go` | `window.waitForLayer` | Modeled | `capIn`, `capLowerLayer` (`waits-for-layer`); `TestVerdictAgreesWithTheModel` (`capLayerWait`) |
| `queuecap.go` | `window.admitAll` | Modeled | `verdictsIn` (no cap while `enforcedCap` is 0); unread queue remains a gap; `TestVerdictAgreesWithTheModel` |
| `queuecap.go` | `window.admitted` | Replayed | `TestVerdictAgreesWithTheModel`: `compareAdmissions` compares each admission's number, head and kind and requires zero readiness time; order and rendered text are not compared |
| `queuecap.go` | `window.admission` | Replayed | `TestVerdictAgreesWithTheModel`: `compareAdmissions` compares number, head, kind and zero `Since`; `Reason`, `Rank`, `Readiness` and order stay outside |
| `queuecap.go` | `window.judgeFree` | Modeled | `capIn` (the cap's kind in place of each free member's); `TestVerdictAgreesWithTheModel` |
| `queuecap.go` | `window.capOrder` | Modeled | `capOrder`, `capBefore` under `RANK_RULE`, effective rank and then own rank; `TestVerdictAgreesWithTheModel` compares resulting verdicts and admission kinds; the code's readiness-time tiebreak and admission-list order remain gaps ("The queue cap and the read gap") |
| `queuecap.go` | `readyBefore` | Modeled | `headNumber` (the model records no time of readiness, `Readiness.Since`); `TestVerdictAgreesWithTheModel` |
| `tail.go` | `TailRemovals` | Modeled | `tailBehindBuilds`, `tailRemovalAllowed` (`removeTail`); `TestWindowCapTailAndNeverReadAgreeWithTheModel` through `ReadWindowTail` |
| `tail.go` | `queueDisorder` | Outside the model | a torn queue read ("Not bound": failed, torn or hidden queue reads) |
| `snapshot.go` | `IssueKeys` | Replayed | `TestVerdictAgreesWithTheModel`, through `modelSnapshot`: `compareJudged` and `compareAdmissions` compare verdicts and admission kinds built from the named issues; byte sorting and deduplication of nonempty keys are not separately compared |
| `snapshot.go` | `RankedIssues` | Replayed | `TestVerdictAgreesWithTheModel`, through `modelSnapshot` and `BuildSnapshot`: `compareJudged` compares verdicts, holders and unread categories derived from canonical ranked or unread issue facts; absent missing issues and named candidate overflow have ordinary Go tests, not model bindings |
| `snapshot.go` | `BuildSnapshot` | Modeled | `wholeRepoKind`, `givesWay` (a read age past the gap, a repository never read); its queue-read rules are gaps; `TestVerdictAgreesWithTheModel` (`modelSnapshot`) |
| `snapshot.go` | `GiveWayUnreadSince` | Modeled | `wholeRepoKind` (`everRead` false past the gap); `TestVerdictAgreesWithTheModel` and `TestWindowCapTailAndNeverReadAgreeWithTheModel` |
| `snapshot.go` | `giveWay` | Modeled | `givesWay`; `TestVerdictAgreesWithTheModel` and `TestWindowCapTailAndNeverReadAgreeWithTheModel` |
| `snapshot.go` | `giveWayAt` | Outside the model | clock: the moment of the next pass |
| `snapshot.go` | `rankOf` | Modeled | `relinked`, `unreadIn` and effective-rank uncertainty; `TestVerdictAgreesWithTheModel` compares verdicts and unread categories through `modelSnapshot`; undecided links, owed link reads and absent issues are distinct production causes abstracted as `issue`, not separately bound ("Issue link and project") |
| `approvalcheck.go` | `ApprovalCheck.CheckMode` | Outside the model | check mode (the approval-check mode gap) |
| `approvalcheck.go` | `ParseApprovalCheck` | Outside the model | parsing of configuration (the approval-check mode gap) |
| `carryproof.go` | `CarryQuestions` | Outside the model | exposes the shared carry-query plan to recorded-snapshot callers; no registered model comparison calls it or compares the selected question set |
| `carryproof.go` | `carryQuestions` | Replayed | `TestWindowCarryAgreesWithTheModel`, through `Evaluator.carry`: the real worker answers the selected base-merge keys and `compareReadiness` compares carry across clean and conflict-resolving merges and refusal across own commits; no query-list or per-layer-base comparison is claimed |
| `carryproof.go` | `ProveCarry` | Replayed | `TestWindowCarryAgreesWithTheModel`, through `Evaluator.carry`: `compareReadiness` compares head-approved, carried and refused readiness derived from `CarryLookups.Answer` (queued pull requests are skipped); missing lookups are not exercised |
| `checkrun.go` | `headTitle` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `codeCheck` parses the title kind and holder numbers and `compareSequencePosts` compares them with `modelCheck`; the cap-tail replay also compares the cap-wait and give-way title kinds |
| `checkrun.go` | `clipTitle` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `codeCheck` parses the holder names joined under the held prefix and `compareSequencePosts` compares them; clipping beyond `maxTitleBytes` stays outside (the rendered-text and truncation gaps) |
| `checkrun.go` | `pullNames` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `codeCheck` parses the `#N` holder names used by `headTitle`, and `compareSequencePosts` compares the numbers; other uses stay outside (the rendered-text gap) |
| `checkrun.go` | `entriesText` | Outside the model | rendered queue-length and admission text (the rendered-text gap in "Record coverage and gaps") |
| `checkrun.go` | `placesText` | Outside the model | rendered cap-wait places text (the rendered-text gap) |
| `checkrun.go` | `aboveText` | Outside the model | rendered count above a cap wait (the rendered-text gap) |
| `checkrun.go` | `capWaitText` | Outside the model | rendered cap-wait summary and admission reason (the rendered-text gap); only `Length`, `Cap` and `Above` are compared separately |
| `checkrun.go` | `layerWaitText` | Outside the model | rendered lower-layer wait and admission reason (the rendered-text gap); the lower-layer verdict field is compared separately |
| `checkrun.go` | `summary` | Replayed | `TestWindowCarryAgreesWithTheModel`: `lineBasis` finds each member's line in the assembled summary and `compareReadiness` compares its readiness basis; full text and truncation stay outside (the rendered-text gap) |
| `checkrun.go` | `queueStaySummary` | Outside the model | rendered queue-stay explanation (the unread queue place and rendered-text gaps) |
| `checkrun.go` | `rankText` | Outside the model | rendered own and inherited board ranks, issue identity, private-project redaction and unread-rank text (the rendered-text gap) |
| `checkrun.go` | `rankWords` | Outside the model | formats own and inherited canonical rank with the caller's visibility/place callback; neither public redaction nor operator-only creation-time text is compared by a model replay |
| `checkrun.go` | `window.effectiveRankText` | Outside the model | rendered inherited-rank text (the rendered-text gap); the carry replay skips this text when it parses readiness |
| `checkrun.go` | `window.admissionRank` | Outside the model | rendered admission rank (the rendered-text gap); `compareAdmissions` does not compare `Admission.Rank` |
| `checkrun.go` | `basisText` | Replayed | `TestWindowCarryAgreesWithTheModel`: `lineBasis` extracts it from `window.line` and `compareReadiness` compares queued, head-approved, carried, checks-unread and refused readiness; other rendered details stay outside |
| `checkrun.go` | `window.line` | Replayed | `TestWindowCarryAgreesWithTheModel`: `lineBasis` identifies the numbered member and extracts its readiness, which `compareReadiness` compares; the rest of the line stays outside (the rendered-text gap) |
| `checkrun.go` | `window.heldSentence` | Outside the model | rendered holder, layer, files and resolution advice (the rendered-text gap) |
| `checkrun.go` | `pathCode` | Outside the model | rendered conflict-file paths (the rendered-text gap) |
| `checkrun.go` | `window.byNumber` | Outside the model | request lookup for rendered holder text and `headOfNumber` (the rendered-text and holder-layer gaps) |
| `checkrun.go` | `window.headOfNumber` | Outside the model | rendered holder-layer text and `judgeHead`'s holder-layer deduplication; `codeView` compares distinct holder numbers, not layers or multiplicity (the holder-layer and rendered-text gaps) |
| `checkrun.go` | `mergeGroupVerdict` | Outside the model | the `MergeGroup` success and its rendered text ("Not bound": merge-group check verdicts) |

The table has 182 rows, one for each declaration: 4 of `rank.go`, 7 of `ready.go`, 49 of `window.go`, 46 of `evaluator.go`, 23 of `evaluator_state.go`, 18 of `queuecap.go`, 2 of `tail.go`, 7 of `snapshot.go`, 2 of `approvalcheck.go`, 3 of `carryproof.go` and 21 of `checkrun.go`.
Of the rows, 69 are Modeled, 28 Replayed and 85 Outside the model; none is left not classified.

#### Delivery window functions the replays drive

This table lists every `func` declaration of the six non-test `delivery/window_*.go` files in `packages/envoy/internal/dispatch`, in file order: `window_checks.go`, `window_facts.go`, `window_queue.go`, `window_reconcile.go`, `window_snapshot.go` and `window_tail.go`.
Other delivery files, including the shared attribution and intake runner, are outside this table; their consumed observations and effects are named in the interface.
The classes have the meanings given in "Production function census".
No row is Modeled: the Quint actions abstract records and complete reads, not these functions' SQL, GraphQL, decoding or adapter decisions.
A Replayed row names the test and the record, plan or posted result it compares; the named comparison does not cover every branch, and each excluded branch stays a gap.
In particular, the model has no loader's subject filter, no concurrent read/write fence, no paged or partial read, no approval-check mode, and no separate unread queue place ("Record coverage and gaps", "Not bound").

| Delivery file | Function | Class | Where |
| --- | --- | --- | --- |
| `window_checks.go` | `windowCheckRuns` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareCheckResults` compares the failed/passed checks decoded from ordinary settlements through `applyWindowChecks`; cancelled and reordered runs remain gaps |
| `window_checks.go` | `reduceWindowChecks` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareCheckResults` compares the results retained after the replay's current settlements and complete reads; mixed, stale and conflicting observations remain gaps |
| `window_checks.go` | `windowCheckResults` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareCheckResults` compares the snapshot's passed, failed and running check names with the model's per-check results |
| `window_checks.go` | `applyWindowChecks` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareCheckResults` compares results after newer settlements; run-id ordering, retained omitted failures and mixed observations are not distinguished |
| `window_checks.go` | `windowView` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareCheckResults` compares the check results decoded from this stored view; canonical sorting and duplicate removal are not separately compared |
| `window_checks.go` | `windowStatusCreated` | Outside the model | parses a commit status's creation time; model replays drive checks, not status-time ordering |
| `window_checks.go` | `windowStatusNews` | Outside the model | detects newer commit statuses independently of check runs; no replay compares that order |
| `window_checks.go` | `mergeWindowStatuses` | Outside the model | merges commit statuses by context and creation time; that observation order is a gap |
| `window_checks.go` | `recordWindowObservation` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` and `compareCheckResults` compare the checks read back after settlement and reconcile writes; locking, refused writes and callback failures stay outside |
| `window_checks.go` | `commitWindowObservation` | Outside the model | transaction and callback-savepoint failure handling; no replay compares those outcomes |
| `window_checks.go` | `windowViewsEqual` | Outside the model | suppresses an unchanged checks-row write; no replay compares write suppression |
| `window_facts.go` | `unreadEdit` | Outside the model | SQL construction for unread-array edits; no replay compares this helper's SQL or array-order decisions |
| `window_facts.go` | `unreadEditOf` | Outside the model | qualified-column form of unread-array SQL; failure and fence marks stay gaps |
| `window_facts.go` | `windowNames` | Outside the model | supplies a non-null SQL array; no replay compares null-array encoding |
| `window_facts.go` | `RecordWindowEnvelope` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `Harness.Deliver` calls it and `compareRecords` compares the resulting heads, approvals, checks and queue facts; malformed payloads and repository filtering are not compared |
| `window_facts.go` | `windowEnvelope.number` | Outside the model | positive pull-request-number validation; no replay sends an invalid number |
| `window_facts.go` | `recordWindowFields` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares the facts written by the driven `pr`, `review` and `checks` envelopes; unhandled kinds and repository filtering stay outside |
| `window_facts.go` | `writeWindowFacts` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares the committed facts after delivered events; transaction failures, timestamp fences and an explicit unread-state input stay outside |
| `window_facts.go` | `recordWindowPullRequestEvent` | Replayed | `TestWindowSequenceAgreesWithTheModel` and `TestWindowCarryAgreesWithTheModel`: record comparisons check driven head and queue events; draft, fork, stack, retarget and reordered-envelope branches remain gaps |
| `window_facts.go` | `recordWindowReview` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares standing approval commits after approval and dismissal events; `TestWindowCarryAgreesWithTheModel` also compares raw standing reviewer identities and commits; opinion ordering and failed writer reads stay outside |
| `window_facts.go` | `recordWindowChecks` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareCheckResults` compares the stored settlement's per-check results; approval-check refresh asks are not exercised |
| `window_facts.go` | `askWindowApprovalCheckRead` | Outside the model | approval-check mode's durable asked id, timestamp and refresh wake |
| `window_facts.go` | `decodeWindowSettlement` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareCheckResults` compares results decoded from the harness's checks envelopes; malformed fields and generation/snapshot conflicts stay outside |
| `window_facts.go` | `recordWindowMergeGroup` | Outside the model | merge-group webhook records and destruction tombstones; the cap-tail replay drives group states through queue reads, not this intake path |
| `window_facts.go` | `recordWindowPush` | Replayed | `TestWindowCarryAgreesWithTheModel`: `Harness.PushMain` sets up the base that the loaded-record and readiness comparisons read; mismatched predecessor and branch-ref refusals are not exercised |
| `window_facts.go` | `writeWindowReview` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares standing approval commits; the carry replay also compares raw reviewer/commit records; timestamp, id and dismissal-order fences stay outside |
| `window_facts.go` | `windowReviewer` | Outside the model | reviewer bot-suffix normalization; no model replay distinguishes alternative spellings |
| `window_facts.go` | `ReadWindow` | Replayed | `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `ReadWindowTail` reads through it, and `compareCapTail` compares the resulting tail plan and dequeue sequence |
| `window_facts.go` | `readWindow` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares the loaded records on its subjects; the loader's excluded subjects, alternate layers and check-mode evidence remain gaps |
| `window_facts.go` | `windowLayers` | Outside the model | selects an in-repository layer for each head branch; fork, closed-read and alternate-layer choices are outside the model replays |
| `window_facts.go` | `windowSubject` | Outside the model | the loader's subject filter, which `modelSnapshot` does not apply ("Not bound") |
| `window_facts.go` | `windowCheckEvidence` | Outside the model | loader evidence in approval-check mode |
| `window_facts.go` | `windowApprovalCheck` | Outside the model | approval-check head, name, answered id and unread/overtaken evidence |
| `window_facts.go` | `windowApprovalCheckOvertaken` | Outside the model | an approval-check run overtaken by the head's check record |
| `window_facts.go` | `readWindowPullRequests` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares the loaded heads, approvals, queue flags and checks; split/absent facts, approval-check mode and historical-read failures remain gaps |
| `window_facts.go` | `windowPullRequestsQuery` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares fields returned by the head/facts/checks join; linking-issue fallback, torn reads and check-mode fields stay outside |
| `window_queue.go` | `WindowReconcile.readQueue` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares recovered queue membership; `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `compareCapTail` compares queue order, entry states and group presence; failed, incomplete and contradicted reads remain gaps |
| `window_queue.go` | `recordWindowQueue` | Replayed | `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `compareCapTail` compares recorded queue order, state and group presence; `AgainstHeld` preservation and its first-read classification stay outside |
| `window_reconcile.go` | `NewWindowReconcile` | Outside the model | constructs and configures a reconcile; no replay compares default configuration choices |
| `window_reconcile.go` | `WindowReconcile.WithHeads` | Outside the model | configures the shared attributor and event broker; model replays do not compare attribution repair |
| `window_reconcile.go` | `WindowReconcile.WithApprovalCheck` | Outside the model | configures approval-check selections and mode |
| `window_reconcile.go` | `windowRepo.gitHubName` | Outside the model | GitHub repository spelling used for head repair |
| `window_reconcile.go` | `settingRepo` | Outside the model | parses the configured repository; invalid-setting refusal is not compared |
| `window_reconcile.go` | `windowRepo.spelledAs` | Outside the model | parses the repository spelling GitHub returned while preserving the setting's key; refusal of an unreadable name is a gap |
| `window_reconcile.go` | `WindowReconcile.Run` | Outside the model | lease, periodic and refresh wake loop; replays call passes directly, and the model assumes fairness |
| `window_reconcile.go` | `WindowReconcile.Refresh` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares approvals and queue facts after refresh; `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `compareCapTail` compares queue-build/result observations; failed refreshes and approval-check asks stay outside |
| `window_reconcile.go` | `WindowReconcile.refreshReads` | Replayed | `TestWindowSequenceAgreesWithTheModel` and `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `compareRecords` and `compareCapTail` compare records after direct approval and queue reads; rate-limit stopping, failed reads and owed attribution links are not compared |
| `window_reconcile.go` | `windowApprovalCheckAsks.with` | Outside the model | unions approval-check asks with direct-read numbers; no model replay configures check mode |
| `window_reconcile.go` | `WindowReconcile.approvalCheckAsks` | Outside the model | reads durable approval-check asks |
| `window_reconcile.go` | `WindowReconcile.answerApprovalCheckAsks` | Outside the model | ends unanswered check asks and marks the check unread |
| `window_reconcile.go` | `WindowReconcile.markApprovalsUnread` | Outside the model | marks unconfirmed approvals unread after a stopped refresh; no model replay drives that failure |
| `window_reconcile.go` | `WindowReconcile.Pass` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares refreshed facts; the cap-tail replay compares complete-read recovery and posted give-way changes; partial and multi-repository reads remain gaps |
| `window_reconcile.go` | `WindowReconcile.repository` | Replayed | `compareCapTail` compares complete-read presence, required-window applicability, base and queue records; partial-read failures and intervening pushes stay outside |
| `window_reconcile.go` | `WindowReconcile.query` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares the head, approval and check facts decoded from the fake GitHub; request pacing, scopes and refusal paths stay outside |
| `window_reconcile.go` | `windowGraphQLRefusal` | Outside the model | formats a refused GraphQL read |
| `window_reconcile.go` | `WindowReconcile.windowClock` | Outside the model | database-clock read used to fence writes; no model replay compares clock or fence failures |
| `window_reconcile.go` | `WindowReconcile.readRules` | Replayed | The cap-tail optional-gate script changes only the fake GitHub rules answer, then runs real reconcile and compares recorded `RequiredChecks`; pagination, code-scanning tools and failed rule reads stay outside |
| `window_reconcile.go` | `windowApprovalCheckSelection` | Outside the model | approval-check GraphQL selection |
| `window_reconcile.go` | `windowApprovalCheckOf` | Outside the model | trusted App, head and newest-run approval-check extraction |
| `window_reconcile.go` | `windowReview.opinion` | Outside the model | review-state and required-field validation; malformed opinions are not exercised by model replays |
| `window_reconcile.go` | `windowGitHubPull.approved` | Outside the model | approval prefilter of the open list; no replay distinguishes this selection from the retained direct read |
| `window_reconcile.go` | `windowDirectRepository.UnmarshalJSON` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares approvals returned by the direct refresh's decoded pull-request aliases; malformed answers stay outside |
| `window_reconcile.go` | `WindowReconcile.readOpen` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares the approved requests' records after complete reads; pagination, refused fields and repository-name failures stay outside |
| `window_reconcile.go` | `WindowReconcile.readRetained` | Outside the model | chooses retained direct reads not answered by the open list, including check-mode arms; no replay distinguishes these selection decisions |
| `window_reconcile.go` | `WindowReconcile.readDirect` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares approval facts after a refresh; missing, closed or malformed direct answers and batches left unread stay outside |
| `window_reconcile.go` | `WindowReconcile.markReviewsUnread` | Outside the model | review-unread marks after a failed direct read; no real-effect model replay drives that read failure |
| `window_reconcile.go` | `WindowReconcile.readPull` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares written heads, approvals and checks; the carry replay compares raw standing reviews; pagination, partial stack reads and fenced writes stay outside |
| `window_reconcile.go` | `WindowReconcile.nextWindowReviewPage` | Outside the model | paged opinion reads; model replays do not compare page traversal or its failures |
| `window_reconcile.go` | `WindowReconcile.writePull` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares the facts written from reads; the carry replay compares raw standing reviews; concurrent fences, stack and check-mode writes remain gaps |
| `window_reconcile.go` | `WindowReconcile.headRow` | Outside the model | repairs or creates the canonical head/attribution row and emits wakes; no model replay compares that repair |
| `window_reconcile.go` | `WindowReconcile.parkLinkReads` | Outside the model | parks link-read debt when no open or merged head can settle it |
| `window_reconcile.go` | `WindowReconcile.readLinkedHeads` | Outside the model | attribution reads owed by issue links, their batches and retry schedule |
| `window_reconcile.go` | `WindowReconcile.answerLinkRead` | Outside the model | generation-fenced link-read settlement or delay and evaluator wake |
| `window_reconcile.go` | `WindowReconcile.readChecks` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareCheckResults` compares the CI results written by successful head reads; failed or absent CI records stay outside |
| `window_reconcile.go` | `notifyFencedReviewRead` | Outside the model | refresh wake after a newer event fences a review read |
| `window_reconcile.go` | `askFencedApprovalCheckRead` | Outside the model | renewed approval-check ask after an event fences its read |
| `window_reconcile.go` | `WindowReconcile.markUnread` | Outside the model | event-fenced unread marking after a failed read; explicit unread `state` and concurrent writes are gaps |
| `window_reconcile.go` | `nextWindowCursor` | Outside the model | rejects an empty or non-advancing page cursor; no replay drives pagination |
| `window_reconcile.go` | `acceptWindowErrors` | Outside the model | distinguishes partial stack/check errors, missing direct answers and whole-read refusal; no model replay supplies these GraphQL errors |
| `window_snapshot.go` | `everyProject` | Outside the model | always permits every project for the process-owned `deliveryrank.LoadEach` read; the sequence replay calls the loader, but no model comparison distinguishes private requested-issue visibility |
| `window_snapshot.go` | `windowLinkedFrom` | Outside the model | linking-issue fallback, rename spellings and byte-order choice ("Issue link and project") |
| `window_snapshot.go` | `Attributor.LoadWindowSnapshot` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares loaded head, approval, queue and check records, and `compareRank` checks known/issue flags, identity, project, carried priority and own board rank; the carry replay also compares raw standing reviews; transaction isolation, private visibility, dependency-closure loading and missing-issue failures stay outside |
| `window_snapshot.go` | `WindowSnapshotInput` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRecords` compares the adapted head, approval, rank, queue and check records; check-mode and queue-stay branches remain gaps |
| `window_snapshot.go` | `withWindowApprovalCheck` | Outside the model | check-mode run and unread-check mapping |
| `window_snapshot.go` | `windowIssueKey` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `compareRank` within `compareRecords` compares the attributed issue key; external-link fallback and owed/unread links stay outside |
| `window_snapshot.go` | `windowPullRequest` | Replayed | `TestWindowSequenceAgreesWithTheModel`: `comparePull` compares heads, approvals, queue flags, checks and known-no-stack records; the carry replay compares raw standing reviews; nonempty stacks and split/absent facts remain gaps |
| `window_tail.go` | `ReadWindowTail` | Replayed | `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `capTailPlan` reads it and `compareCapTail` compares the removal plan and resulting tail-first dequeue mutations; read/plan times and refusal causes stay outside |
| `window_tail.go` | `tailEntries` | Replayed | `TestWindowCapTailAndNeverReadAgreeWithTheModel`: `stepCapTail` executes the returned entry numbers and `compareCapTail` compares their tail-first dequeue sequence; entry metadata is not fully compared |

The table has 88 rows: 11 of `window_checks.go`, 25 of `window_facts.go`, 2 of `window_queue.go`, 41 of `window_reconcile.go`, 7 of `window_snapshot.go` and 2 of `window_tail.go`.
Of the rows, none is Modeled, 39 are Replayed and 49 Outside the model; these classes name only the stated comparisons, not new execution results.


#### Conflict worker functions the replays drive

Each row is one `func` declaration of `batch.go`, `client.go`, `worker.go`, `method.go`, `gitrepo.go`, `origin.go`, `packs.go` and `stats.go` in `packages/envoy/internal/dispatch/mergewindow/conflicts`, in file order.
These eight files are every non-test Go file of the package; its `_test.go` files and the `conflictstest` package are test code and are out.
The classes are the census's.
No row is Modeled: no Quint definition computes ancestry, re-merges or conflicts with Git, since `push` chooses `forward` and `resolved` and the conflict answers come from `CATALOG` ("Record coverage and gaps", `ConflictKey` / `Answers`).
Every harness replay answers `/v1/conflicts` with a model-backed stand-in (`newModelWorker` in `model_sequence_test.go`, `carryDriver.worker` in `model_carry_test.go`), and only the carry replay serves `/v1/forward-merges` from the real handler; the verdict and stack-join replays call no function of the package.
"The conflict method" below is that real `/v1/conflicts` path, which no replay reaches.
A Replayed row computes or returns part of a `ForwardMergeAnswer` on the carry replay's real path, or carries answers that a replay compares the results of.
An Outside row is not called by any replay, or is called only to construct, validate, fetch, lock, cache, count or maintain, and no replay compares that decision.

| Worker file | Function | Class | Where |
| --- | --- | --- | --- |
| `batch.go` | `NewBatch` | Outside the model | constructs the direct canonical worker without HTTP routes; no registered model comparison builds it |
| `batch.go` | `Batch.Conflicts` | Outside the model | direct validated conflict batches; registered model comparisons use the HTTP client and model-backed conflict stand-ins instead |
| `batch.go` | `Batch.ForwardMerges` | Outside the model | direct validated forward-merge batches; the carry comparison uses the HTTP handler rather than this entry point |
| `batch.go` | `Batch.WaitMaintenance` | Outside the model | direct worker maintenance wait; no registered model comparison exercises this lifecycle |
| `client.go` | `NewClient` | Outside the model | constructs the evaluator's worker client over a stand-in or the real handler |
| `client.go` | `Client.post` | Replayed | `TestWindowSequenceAgreesWithTheModel`, `TestWindowCapTailAndNeverReadAgreeWithTheModel` and `TestWindowCarryAgreesWithTheModel`: sends each request and decodes each answer that the compared verdicts and readiness depend on; its refusals (a status other than 200, an answer it cannot decode) are not compared |
| `client.go` | `Client.Conflicts` | Replayed | the same replays: carries the stand-in's conflict answers, from which the compared verdicts follow; its refusal of an answer list of the wrong length is not compared |
| `client.go` | `Client.ForwardMerges` | Replayed | `TestWindowCarryAgreesWithTheModel`: carries the real worker's `ForwardMergeAnswer`s to `Evaluator.carry`, and `compareReadiness` compares readiness derived through `ProveCarry`; the client forwards any context deadline to `forwardBy`, but deadline timing, partial/error responses and splitting into requests of 64 pairs are not compared |
| `worker.go` | `NewHandler` | Outside the model | constructs the real worker that the carry replay serves `/v1/forward-merges` from (`carryDriver.worker`) |
| `worker.go` | `NewUnchangedHandler` | Outside the model | the original per-question conflict method; no replay builds it |
| `worker.go` | `newWorker` | Outside the model | the shared worker's slots and caches; the carry comparison constructs it through `newHandler`, but compares no construction decision |
| `worker.go` | `newHandler` | Outside the model | the HTTP routes over the shared worker |
| `worker.go` | `handler.ServeHTTP` | Replayed | `TestWindowCarryAgreesWithTheModel`: serves the forward-merge route whose response `Client.ForwardMerges` reads |
| `worker.go` | `IsFullSHA` | Outside the model | validation of a commit SHA of a questions or answers file (`mergewindowreplay`, `merge-window-replay`); no replay compares a refusal |
| `worker.go` | `CheckRepo` | Outside the model | repository-name validation; no replay compares a refusal |
| `worker.go` | `parseRepo` | Outside the model | validation of a request's repository; the carry replay's requests pass it, and no refusal is compared |
| `worker.go` | `parseCommit` | Outside the model | validation of a commit SHA, as `parseRepo` |
| `worker.go` | `parseConflicts` | Outside the model | validation of a request to the conflict method |
| `worker.go` | `parseForwardMerges` | Outside the model | validation of a forward-merge request; the carry replay's requests pass it, and no refusal is compared |
| `worker.go` | `decode` | Outside the model | request decoding; no malformed request is compared |
| `worker.go` | `respond` | Replayed | `TestWindowCarryAgreesWithTheModel`: encodes the forward-merge response the client decodes |
| `worker.go` | `clip` | Outside the model | the bound of an error answer's text; no replay compares an error answer |
| `worker.go` | `capFiles` | Outside the model | the conflict method's bound of an answer's files |
| `worker.go` | `errorAnswer` | Outside the model | the conflict method's error answer |
| `worker.go` | `forwardErrorAnswer` | Outside the model | a forward-merge error answer; no replay compares one, and the model has no failed forward-merge read |
| `worker.go` | `handler.conflicts` | Outside the model | the conflict method's route |
| `worker.go` | `cacheKeyOf` | Outside the model | the conflict method's answer cache |
| `worker.go` | `handler.answerAll` | Outside the model | the conflict method's cached answers and batches |
| `worker.go` | `handler.landAll` | Outside the model | the conflict method's kept landings |
| `worker.go` | `handler.answerBatch` | Outside the model | the conflict method's sub-batches |
| `worker.go` | `handler.finalizeAnswer` | Outside the model | the conflict method's answers and their caching |
| `worker.go` | `handler.eachPrepared` | Replayed | `TestWindowCarryAgreesWithTheModel`: prepares each pair's commits and fills its answer through `forward`; its prepare and slot failures (`fail`) are not compared |
| `worker.go` | `handler.answer` | Outside the model | the unchanged handler's answer, which no replay builds |
| `worker.go` | `handler.acquire` | Outside the model | comparison slots; no replay compares a wait for one |
| `worker.go` | `handler.release` | Outside the model | comparison slots |
| `worker.go` | `handler.cached` | Outside the model | the conflict method's answer cache |
| `worker.go` | `handler.remember` | Outside the model | the conflict method's answer cache |
| `worker.go` | `handler.forwardMerges` | Replayed | `TestWindowCarryAgreesWithTheModel`: routes the decoded request through `forwardBy`, then responds with proofs whose derived readiness `compareReadiness` compares; request refusal, deadline/error branches and logging are not compared |
| `worker.go` | `handler.forwardBy` | Replayed | `TestWindowCarryAgreesWithTheModel`: `compareReadiness` compares readiness derived from real proofs returned by its zero-deadline `forwardAll` fallback; the harness's fake deadlines expose only a parent's deadline, and this replay supplies no real parent deadline. Future-deadline collection, response timing and late/error answers remain outside |
| `worker.go` | `forwardAnswers.put` | Outside the model | collects a pair's result only while its work context is live, on `forwardBy`'s future-deadline branch; no model replay compares this collection or the rejection of late/cancelled answers, and the carry replay's zero-deadline fallback does not call it |
| `worker.go` | `forwardAnswers.take` | Outside the model | reads collected answers in pair order and supplies deadline error answers for unfinished pairs; that future-deadline branch, partial results and late/error-answer boundary are unobserved by model comparisons |
| `worker.go` | `handler.forwardAll` | Replayed | `TestWindowCarryAgreesWithTheModel`, through `forwardBy`'s zero-deadline fallback: `compareReadiness` compares readiness derived from each pair's real proof at the request's base; commits are fetched together and no recorded base is moved, but fetch failures and the exact pair plan are not compared |
| `worker.go` | `handler.forward` | Replayed | `TestWindowCarryAgreesWithTheModel`: builds successful `ForwardMergeAnswer` proof flags and merge metadata from `forwardMergeOnly`, consumed by `ProveCarry` and checked through `compareReadiness`; error answers are not compared |
| `method.go` | `gitRunner.merge` | Outside the model | the conflict method: one merge with its named refs, conflict entries and messages |
| `method.go` | `newMergeResult` | Outside the model | the conflict method: a merge result |
| `method.go` | `parseConflictEntries` | Outside the model | the conflict method: the stage entries of a conflicted `merge-tree` |
| `method.go` | `parseConflictMessages` | Outside the model | the conflict method: the conflict messages of a `merge-tree` |
| `method.go` | `gitRunner.squash` | Outside the model | the conflict method: a tree written as one commit |
| `method.go` | `gitRunner.judge` | Outside the model | the conflict method: whether landing the head adds a conflict to the protected head |
| `method.go` | `gitRunner.land` | Outside the model | the conflict method: the change the queue lands and its parent |
| `method.go` | `repository.land` | Outside the model | the conflict method: a kept landing |
| `method.go` | `gitRunner.computeBefore` | Outside the model | the conflict method: step 2's merge of parent and protected head |
| `method.go` | `repository.beforeStep` | Outside the model | the conflict method: a kept step 2 merge |
| `method.go` | `gitRunner.mergeTreeFullBatch` | Outside the model | the conflict method: batched `merge-tree --stdin` |
| `method.go` | `parseMergeTreeFullStdin` | Outside the model | the conflict method: output of a batched `merge-tree` |
| `method.go` | `hasMovedAsideSuffix` | Outside the model | the conflict method: git's moved-aside path suffix |
| `method.go` | `gitRunner.steps` | Outside the model | the conflict method: the judge of one change on the base |
| `method.go` | `normalNames` | Outside the model | the conflict method: paths without git's moved-aside suffixes |
| `method.go` | `comparison.entry` | Outside the model | the conflict method: a tree entry |
| `method.go` | `comparison.unlabelled` | Outside the model | the conflict method: a file without conflict labels |
| `method.go` | `stripConflictLabels` | Outside the model | the conflict method: conflict marker labels removed |
| `method.go` | `gitRunner.readRenames` | Outside the model | the conflict method: the change's renames |
| `method.go` | `repository.readRenames` | Outside the model | the conflict method: kept renames |
| `method.go` | `isBlobMode` | Outside the model | the conflict method: a blob's tree mode |
| `method.go` | `isPlainFileMode` | Outside the model | the conflict method: a plain file's tree mode |
| `method.go` | `addAncestorDirs` | Outside the model | the conflict method: a path's directories |
| `method.go` | `parseDiffTreeRaw` | Outside the model | the conflict method: raw `diff-tree` output |
| `method.go` | `gitRunner.diffTreeRaw` | Outside the model | the conflict method: one raw `diff-tree` |
| `method.go` | `hasDisallowedStatus` | Outside the model | the conflict method: a diff status the short cut refuses |
| `method.go` | `repository.changeDiff` | Outside the model | the conflict method: a kept diff from parent to change |
| `method.go` | `repository.protSummary` | Outside the model | the conflict method: a kept summary of the protected head |
| `method.go` | `canShortCircuitClean` | Outside the model | the conflict method: a clean answer from disjoint paths |
| `method.go` | `parseCatFileBatch` | Outside the model | the conflict method: `cat-file --batch` output |
| `method.go` | `repository.unlabelledBlobHashes` | Outside the model | the conflict method: kept hashes of unlabelled blobs |
| `method.go` | `comparison.compare` | Outside the model | the conflict method: the file comparison after a clean step 3 |
| `method.go` | `comparison.compareOptimized` | Outside the model | the conflict method: that comparison with kept results |
| `method.go` | `comparison.compareUnchanged` | Outside the model | the conflict method: that comparison as the unchanged handler makes it |
| `gitrepo.go` | `newMemoCache` | Outside the model | a repository's bounded caches, made with its clone record |
| `gitrepo.go` | `memoCache.get` | Replayed | `TestWindowCarryAgreesWithTheModel`: returns `forwardMergeOnly`'s re-merge verdict for each merge commit (`conflictMerges`); the cache's reuse, single flight and eviction are not compared |
| `gitrepo.go` | `waitFlight` | Outside the model | a wait for another caller's identical computation; not compared |
| `gitrepo.go` | `memoCache.putLocked` | Outside the model | cache store and eviction |
| `gitrepo.go` | `memoCache.lookupBatch` | Outside the model | the conflict method's kept landings |
| `gitrepo.go` | `memoCache.putBatch` | Outside the model | the conflict method's kept results |
| `gitrepo.go` | `memoCache.clear` | Outside the model | cache reset on a new clone or a base move |
| `gitrepo.go` | `handler.repository` | Outside the model | finds or makes a repository's clone record and refuses a bad name or path |
| `gitrepo.go` | `repository.prepareAll` | Outside the model | fetches a request's commits; no replay compares a failed fetch |
| `gitrepo.go` | `repository.prepare` | Outside the model | one fetch and its work count |
| `gitrepo.go` | `repository.recordHaveCommit` | Outside the model | the clone's cache of known commits |
| `gitrepo.go` | `repository.fetchMissing` | Outside the model | probes for and fetches the commits the clone lacks |
| `gitrepo.go` | `repository.create` | Outside the model | makes the bare, blobless clone on first use |
| `gitrepo.go` | `repository.worked` | Outside the model | counts work toward maintenance (`maintainEvery`) |
| `gitrepo.go` | `repository.workedN` | Outside the model | starts a maintenance pass at its count |
| `gitrepo.go` | `repository.startMaintenance` | Outside the model | maintenance |
| `gitrepo.go` | `repository.enterBase` | Outside the model | the conflict method's base move, which `forwardAll` does not make |
| `gitrepo.go` | `repository.recordedBase` | Outside the model | the conflict method's recorded base |
| `gitrepo.go` | `repository.precedes` | Outside the model | the conflict method's order of bases |
| `gitrepo.go` | `repository.moveBase` | Outside the model | the conflict method's base move |
| `gitrepo.go` | `repository.borrowComparison` | Outside the model | the conflict method's pooled comparison repositories |
| `gitrepo.go` | `repository.returnComparison` | Outside the model | the conflict method's pooled comparison repositories |
| `gitrepo.go` | `repository.landOne` | Outside the model | the conflict method's kept landing |
| `gitrepo.go` | `repository.judgeBatch` | Outside the model | the conflict method's batch judgement |
| `gitrepo.go` | `repository.judgeUnchanged` | Outside the model | the unchanged handler's judgement |
| `gitrepo.go` | `repository.forwardMergeOnly` | Replayed | `TestWindowCarryAgreesWithTheModel`: decides clean-only `ForwardMergeOnly` and `BaseMergesOnly`, which also accepts conflict-resolving base merges but rejects an own commit or an own edit in a clean merge. It lists `ConflictMerges` as metadata. The replay constructs real commits from the model's push choices (`carryDriver.merge`, `carryDriver.build`); `compareReadiness` compares the readiness `ProveCarry` derives |
| `gitrepo.go` | `repository.maintain` | Outside the model | maintenance pass |
| `gitrepo.go` | `repository.writeRollUp` | Outside the model | maintenance roll-up |
| `gitrepo.go` | `repository.pruneFetchedRefs` | Outside the model | maintenance ref pruning |
| `gitrepo.go` | `repository.collectTrash` | Outside the model | maintenance trash |
| `gitrepo.go` | `repository.dropRolled` | Outside the model | maintenance removal of rolled packs |
| `gitrepo.go` | `discardPackFile` | Outside the model | maintenance removal of one pack file |
| `gitrepo.go` | `gitRunner.execute` | Replayed | `TestWindowCarryAgreesWithTheModel`: runs the `merge-base`, `rev-list` and `merge-tree` reads whose output `forwardMergeOnly` reads; its fixed configuration and environment, and its fetch and probe calls, are not compared |
| `gitrepo.go` | `gitRunner.run` | Replayed | as `gitRunner.execute`, with the origin as remote |
| `gitrepo.go` | `gitRunner.local` | Outside the model | git with no remote: the fetch probe, `initBare` and `precedes` |
| `gitrepo.go` | `gitRunner.isAncestor` | Replayed | `TestWindowCarryAgreesWithTheModel`: the ancestry prerequisite of both carry flags |
| `gitrepo.go` | `gitRunner.initBare` | Outside the model | makes an empty bare repository |
| `gitrepo.go` | `gitError.Error` | Outside the model | git's error text |
| `gitrepo.go` | `gitError.Unwrap` | Outside the model | git's error cause |
| `gitrepo.go` | `exitOne` | Replayed | `TestWindowCarryAgreesWithTheModel`: reads git's exit status 1 as no ancestor in `isAncestor` and as a conflicted re-merge in `forwardMergeOnly` |
| `origin.go` | `ReadOnlyOrigin.URL` | Outside the model | the temporary local origin's URL; no registered model comparison uses this origin |
| `origin.go` | `ReadOnlyOrigin.Close` | Outside the model | removal of owned temporary origin scratch after worker maintenance; no registered model comparison exercises this lifecycle |
| `origin.go` | `OpenReadOnlyOrigin` | Outside the model | creates a temporary file origin over a captured clone's common object store without modifying the source; no registered model comparison uses this local boundary |
| `origin.go` | `runIsolatedGit` | Outside the model | isolated local Git commands for the temporary origin; no registered model comparison calls this helper |
| `packs.go` | `repository.listPacks` | Outside the model | maintenance: the clone's packs |
| `packs.go` | `repository.packRemnants` | Outside the model | maintenance: files of no pack git reads |
| `packs.go` | `idxObjects` | Outside the model | maintenance: a pack index's object count |
| `packs.go` | `rollUp` | Outside the model | maintenance: the packs a pass rolls into one |
| `packs.go` | `rollCount` | Outside the model | maintenance: how many packs to roll |
| `stats.go` | `Stats` | Outside the model | worker statistics read by `cmd/merge-window-replay/bound.go`, `mergewindow/conflict_test.go` and the worker's tests; none of the model-comparison replays calls it |
| `stats.go` | `MaintainAfter` | Outside the model | maintenance scheduling used by `cmd/merge-window-replay/bound.go` and worker tests, not by the model-comparison replays |
| `stats.go` | `WaitMaintenance` | Outside the model | maintenance wait used by `cmd/merge-window-replay/bound.go`, `sample.go` and worker tests, not by the model-comparison replays |
| `stats.go` | `handler.waitMaintenance` | Outside the model | shared maintenance wait for the HTTP worker and direct batches; no registered model comparison compares its lifecycle |
| `stats.go` | `heldRepository` | Outside the model | the existing-repository lookup used by `Stats` and `MaintainAfter` |
| `stats.go` | `repository.recordGit` | Outside the model | statistics of git calls, which `execute` records |
| `stats.go` | `repository.recordPass` | Outside the model | statistics of maintenance passes |
| `stats.go` | `repository.recordBaseMove` | Outside the model | statistics of base moves |
| `stats.go` | `keepLatest` | Outside the model | the bound of kept statistics |
| `stats.go` | `gitSubcommand` | Outside the model | the statistics key of a git call |

The table has 136 rows, one for each declaration: 4 of `batch.go`, 4 of `client.go`, 35 of `worker.go`, 34 of `method.go`, 40 of `gitrepo.go`, 4 of `origin.go`, 5 of `packs.go` and 10 of `stats.go`.
The declaration-count command is `awk '/^func /{n++} END{print n}'` over those eight files; it is not a model comparison.
Of the rows, none is Modeled, 16 are Replayed and 120 Outside the model; none is left not classified.
A Replayed row names a comparison path, not a result: no row binds anything before its run passes ("Results at this revision").

### Stack deadlock controls

Two controls restore stack deadlocks that R7 excludes.
The model adds no rule to make a check pass.
Each control changes the evaluator's call, not the property, and must reproduce its saved failure.
The current inheritance and shared-head rules are stated in "Stacks".

1. **The lower layer's own rank.** A layer's own merge lands only itself and the layers below it. So the rule before the decision judged it at its own run's rank, while the layers above it were judged at the run's. Take the approved case of the run-rank decision: a ready top layer at P0, a ready lower layer at P1 board `U`, and a ready pull request at P1 board `B` that conflicts with the lower layer both ways. The top layer is Free, as the decision requires, the middle pull request is Held by the top layer, and **the lower layer is Held by the middle one**. GitHub merges a layer only when every layer below it passes its required checks. So the run cannot enter while the lower layer is held, and the middle pull request waits for a run that cannot merge, which violates `topReachesQueue`. **Decided:** the lower layer takes the upper layer's rank. **Control:** `no-inheritance` (`noInheritance`). `stackLowerLayerBlocksTheRunTest` pins its saved state with every fair action disabled, and its TLC run on the `stack-rank` fixture must violate `topReachesQueue` again. `nativeStackLowerAloneTakesTheUpperRankTest` and `nativeStackFullRunEntersTest` are the decided rule on the same state.
2. **A shared head that a layer joins.** A head that a stack layer shares with another pull request carries one check run, and R6 gives every pull request at it the top ready one's verdict. When that verdict names a holder in the layer's own stack, the layer's line says it waits for a pull request that its own merge lands. `judge` excludes a Q in the subject's stack, so the rule named such a holder only through another pull request at the head. `sharedHeadLayerTest` pins the case: 3 and 4 share a head, 4 is ready and held by 2, and 3 is the layer under 2, so 3's line names 2. GitHub then merges neither: 2's merge lands 3, whose head's check fails, and 4 waits for 2. **Decided:** a pull request at a layer's head imports no holder from that layer's stack, and `stackNeverHoldsItself` states it for every pull request at the head. **Controls:** `same-stack-alias` and `same-stack-alias-deadlock` (`sameStackAlias`). Under them `sharedHeadLayerTest` names 2 again, and `sharedHeadLayerOldRuleDeadlocksTest` pins the state with request 1 closed and every fair action disabled. On the `shared-layer` fixture they must violate `stackNeverHoldsItself` and `topReachesQueue`. `sharedHeadLayerNamesNoStackHolderTest` and `sharedHeadLayerStackEntersTest` are the decided rule on the same states.

Both had one root: a layer's verdict was read apart from the run that will land it, while GitHub reads every layer's check before it merges that run.

The shared-head deadlock used to violate the conflict-release and top-entry properties even when the evaluator ran. `sharedHeadTopEntersTest` replays the case under the current rule. `sharedHeadOldRuleDeadlocksTest` and the planted fault `shared-head-per-member` keep the old outcome visible.

A dismissed approval can be restored before the evaluator posts. If the holder then waits for an unfinished issue, it neither enters nor merges, so a new verdict that removes the hold need not come. `restoredApprovalBeforeEvaluationKeepsConflictHoldTest` observes the hold on current facts. `sustainedApprovalLossReleasesConflictHoldTest` observes the opposite case, where the approval does not return.

### A member's own unread fact at a shared head, found by the Go replay

`TestVerdictAgreesWithTheModel` ("Trace contract for the Go replays") found the model and the window's code apart at a shared head. Take the state of `sharedHeadMemberOwnUnreadChecksTest`: #3 is approved at head 2, which it shares with #2, and the read of its checks failed, so it is not ready and its readiness names `checks`; #2 is ready, is the head's top, and nothing holds it. The model showed #3 Free with no unread fact, and head 2 passing. The code shows #3 Not judged on `the checks of #3 at <head>`, and head 2 failing:

- `window.go`, `judge`: an unread trunk or broken chain marks a nonqueued subject `subjectUnread`; `ownUnread` supplies the same flag for its unread delivery rank or readiness fact.
  A repository unread as a whole marks its nonqueued subjects so too, which the model states as `wholeRepoKind` (`judgeIn`).
- `window.go`, `judgeHead`: `// A shared passing check would let the unread member enter the queue, too.` and `case w.queued(i), own[k].subjectUnread:` keep that member's own verdict.
  `render` fails a head with a Not judged member unless a queued member keeps the head's success.

The model's `evaluateHeadIn` kept the own verdict of a queued member alone and gave every other member the top's, so it dropped the member's own unread fact that `judgeRun` had just put in its verdict. A member whose own delivery rank is unread was shown the same way (`sharedHeadMemberOwnUnreadRankTest`: #4 at head 2, approved only at the older head 5, with the read of its issue link failed). No sampled trace reached either state; a probe of the first state found it.

The rule is R8 (the window's spec, b-r-unknown): a failed read gives no new success. It settled the earlier case of a subject's own unread delivery rank (`subjectOwnUnreadRankNeverFreeTest`, the own unread facts `judgeRun` adds), and it settles this one the same way. **The fix:** `subjectUnread` is the code's condition, written once: the subject's trunk not read or its chain broken, or `ownUnread`, its own unread delivery rank and readiness fact, which `judgeRun` adds to its verdict. `evaluateHeadIn` keeps the own verdict of a nonqueued member for which it holds. No property and no planted-fault field changed.

**The tests.** `sharedHeadMemberOwnUnreadChecksTest` and `sharedHeadMemberOwnUnreadRankTest` in `merge_window_test.qnt` pin both states: the member Not judged on its own fact (`checks`, `issue`), the top Free and the head failing, with a control in which the fact is read and the head passes. Both failed on the model before the fix, at the member's verdict. The scripted runs `sharedHeadOwnUnreadChecks` and `sharedHeadOwnUnreadRank` of `packages/envoy/internal/dispatch/mergewindow/testdata/model_scenarios.qnt` start from the same states, except that #3's issue in `sharedHeadOwnUnreadChecks` is of project A. With project B, #4's verdict names #3's state because the shared board order ranks #3 above #4. Earlier replays excluded that state; v28 now compares it and reports a demonstrated rank-caused difference separately. `TestVerdictAgreesWithTheModel` replays each script and requires its named state. Before the fix it failed on each at state 0, head 2: `#3: the model says free, held by [], unread []; the code says not-judged, held by [], unread [checks] (["the checks of #3 at model-c"])`, and the same for #4 with `["the Dispatch issue of #4"]`.

The fix changed one earlier case. `sharedHeadTest` moved 4 onto 2's head with its facts still read at its old head 4, so 4's own `state` was unread, which its R6 assertion (4 not ready shows 2's verdict) did not mean; under the fix 4 kept its own Not judged verdict and the assertion failed. The test now reads 4's facts at its new head for that assertion, and asserts the R8 verdict for the old state: 4 Not judged on `state`. That assertion fails on the model before the fix.

### The queue cap and the read gap against the producers' code, for the conformance replay

The model states R26, R4 and R8 as the spec does. Read beside the producers' code (`queuecap.go`, `tail.go` and `window.go` at `331506f98`; `window.go` and `snapshot.go` at `e6e895757`), these are the differences the conformance replay must settle once that code is on the base. None is a violation of a hold property; each is a case where the model and the code may give different verdicts on the same facts.

- **A ready run on a lower layer that is not ready.** The code orders a head after every head that holds a layer below it (`capOrder`, eligibility), so a lower layer that is not ready waits behind a ready head of lower rank, and the ready upper layer then waits for that layer (`WaitsForLayer`). The model gives the upper layer's run its places at the run's rank (R7: a run is judged at its highest ready effective rank; R26: highest effective rank first), so the run, lower layer included, goes first. `capStackTest` (`unready`) pins the model's verdict.
- **The layer above a lower layer that waits for the cap.** The code names it `WaitsForLayer` and counts it above later waits only where its lower layers are counted; the model frees a run together or makes its head wait for the cap. The model names `waits-for-layer` only where the lower layer's head is neither a head the cap judges nor kept a success by a queued request.
- **Heads of one rank.** The code orders heads of one effective and own rank (below) by the time a request became ready (`Readiness.Since`), then by number; the model, which records no time, by number. A replay with no approval time recorded orders them alike.
- **Heads of one effective rank.** Cap entry follows R1's total order: effective rank, then own rank, each by board rank, then creation time, then key, and only then the time of readiness and the number. Current `capOrder` in `queuecap.go` compares each candidate's sources (`capCandidate.sources`: each ready request at the head and each ready upper layer that lends it its whole rank, `window.go`, `lend`) through `CompareRank` and `deliveryrank.CompareRanked`, effective rank, then own rank. The model takes the effective ranks a head takes places at (`capRanksAt`), then the own ranks of the sources that give the head that rank (`capOwnAt`: a layer of `capLayersAt` or a ready upper layer that lends one its rank, whose own rank with the ranks it takes by the `blocked_by` rule, `capSourceRanks`, is among the head's). So an unfinished prerequisite and the issue it blocks, at one effective rank, take places by their own ranks (`capInheritedTieByOwnRankTest`, `capInheritedTieByOwnCreationTest`), and so do a stack's heads (`capInheritedTieBeforeStackTest`); a shared head reads its ready requests only (`capInheritedTieAtSharedHeadTest`). Conflict holds read the effective rank alone: one effective rank holds nothing, whatever the own ranks (`capInheritedTieHoldsNothingTest`); a hold by own rank has no allowance. The pre-integration comparator without `blocked_by` inheritance remains the historical rank control, not current production order; its allowance closes when `rankProbe` finds the canonical creation/key order ("Trace contract for the Go replays").
- **The queue record.** The code reads the queue from Dispatch's last read, with each entry's state and GitHub's position, and judges every head Not judged on `the merge queue of <repo>` while that read is missing, old, torn or older than a queue fact; it keeps a published run for a request whose queue move waits for a read. The model reads GitHub's queue membership.
- **The combination.** #7274 has no give-way and #7256 no cap. R8 turns the cap off during a give-way, as the model does (`verdictsIn`); the code on the base must do the same.

These agree with the code, read for the review of the model at `dd481897`:

- **A rank the cap could not read.** The cap sets aside, Not judged, only a candidate with a source whose `Rank` is not `Known` (`queuecap.go` at `331506f98`, `admit`: `if slices.ContainsFunc(c.sources, func(s int) bool { return !w.prs[s].Rank.Known })`, then `w.judgeFree(heads[c.head], judgement{kind: NotJudged, unread: f})` for each such candidate). The model sets aside an unread rank or issue link of a source (`capUnreadAt`). `capByRank`'s "every other rule frees" reads the verdict before the cap (`evaluateHeadIn`).
- **The read age.** Only the complete reconcile writes `read_at` (`delivery/window_reconcile.go` at `e6e895757`, lines 496 to 503: `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) ... read_at = excluded.read_at`, with `queue.started`); the other write of that table moves only the base (`delivery/window_facts.go`, line 464: `update merge_window_repositories set base_sha = $3`), and `mergewindow/snapshot.go` (lines 9 and 10) says a partial read does not renew it. So a delivered queue event's queue read (`readQueueMembership`) renews no read age, as in the model.
- **The tail removal's timing.** `TailRemovals` (`tail.go` at `331506f98`) plans the one removal "that comes when a cap first applies to a repository" and lists nothing while the repository's facts or its queue are not read; a role dequeues what it lists. The model runs it only while the cap first applies (`tailPending`), which the review of `dd481897` found it did not: there it could run at any later step, after entries under the cap or after a give-way (`noTailRemovalAfterEntryTest`, `noTailRemovalAfterGiveWayTest`).

## Interface to a larger system model

The production window consumes canonical issue ranks, pull-request identity and head, approval and each required check's result at heads, each head's conflict with the base, base-merge carry proofs, conflict answers at a base, queue events, the repository's queue cap and its complete-read age.
`Attributor.LoadWindowSnapshot` reads each issue's board rank, creation time, status and unfinished `blocked_by` closure through `deliveryrank.LoadEach`, then supplies `DeliveryRank.Ranked` with own and effective ranks.
Resolved priority is carried for readers, not used to rank.
The model records `blocks` and `finished` as finite source facts; `modelSnapshot` resolves their raw counterparts through `deliveryrank.RankEach` ("Record coverage and gaps").
Several observations can be stale, absent or reordered.
An approval can be at an older head, head-scoped facts can be unread, and a GitHub event can be delayed or lost until the reconcile reads GitHub.
Rank, issue links and `blocked_by` links are Dispatch's records.
Queue caps are deployment settings; the rank rule is one, with no setting.

Review-mode subject selection is described in "State and definitions": the model requires `not(p.draft)`, with `draft` constant false, while the code's `subject` and `Ready` accept a queued draft (`window.go`, `subject`; `ready.go`, `Ready`).
The loader's earlier `windowSubject` filter and the queued-draft, draft-refusal and explicit unread-state paths remain gaps ("Not bound").
Readiness is the model's `readiness` result over the rows in "State and definitions", an abstraction of production `Ready` and `approvalReadiness`, not a copy of every branch.

Environment actions may occur in any enabled order.
Cached input snapshots and overlapping or reordered posting passes are outside this atomic evaluator boundary.

Emitted observations are one posted verdict per head, with each member's number, kind, conflict holders (entries already in the queue among them), unread reasons, the cap's wait (the queue's length, its cap, how many wait above) and the lower layer waited for; a give-way verdict passes and names the unread fact `repository`. The merger can enter a request on a passing **posted** verdict before it is recomputed. The window emits one removal: the queue's tail, once, when a cap first applies. GitHub emits group creation, group results, and queue exits with causes. Under weak fairness, lag is finite but unbounded in steps; without it, the model permits indefinite lag.

Production cap waits also carry `CapWait.Taken`, `CapWait.Given` and `CapWait.Needed` for the rendered summary.
These fields are named display gaps, with no model fields and deliberately no `codeView` comparison ("Not bound").

The concepts shared with a workflow model are the issue key, the pull-request number and the pull-request head.
A system projection keeps `state.facts.prs[n].rank.issueKey`, `state.facts.prs[n].head`, GitHub's queue membership (`state.queue` and `state.facts.prs[n].queued`), Dispatch's recorded membership (`state.recorded.prs[n].queued`), `state.recorded` and `state.posted[head]`, including its member-number map and observed facts.
It also keeps group membership and results (`state.groups`) and queue-exit members, cause and actor (`state.lastExit`).
It keeps outstanding evaluation state (`state.pending`), a set of pull-request numbers, not heads.
It must not replace the head-keyed map with one verdict per request, drop the difference between unread and absent, merge Dispatch's records into the inputs, or read a stale pass as a current judgment.
`entered`, `wasHeld`, `freed`, `landed`, `stackLanded` and the sticky safety flags are test observations, not emitted production fields (`merge_window.qnt`, `State`).
The enclosing system model is not defined here.

A projection that keeps stacks also keeps each request's `headRef`, `baseRef`, `stack` and `stackKnown`, from which `chainOf` and `trunkOf` derive its landing run and its trunk, and `effectiveRanksWith` the ranks it inherits through that run.

The table below lists each production observation the window consumes and each effect it emits, with where the code holds it.
Its last column says whether the model represents it (its Quint field or action), abstracts it (and how), or leaves it out.
Each part left out is a named gap: design-only, and no check binds it.
The sections it names hold the detail.

| Production observation or effect | Where the code holds it | In the model |
| --- | --- | --- |
| Pull-request state and stack (consumed) | `pull_request_heads` supplies number, head, branches, open state and issue attribution (`windowPullRequestsQuery` in `delivery/window_facts.go`); `PullRequest` (`Head`, `FactsHead`, `HeadRef`, `BaseRef`, `Draft`, `Stack`, `StackKnown`) in `model.go`; the reconcile's `windowPullSelection` in `delivery/window_reconcile.go` reads `number`, `state`, `updatedAt`, `headRefOid`, `headRefName`, `baseRefName`, `isCrossRepository`, `isDraft`, `mergeable`, `stack{number baseRefName}`, `latestOpinionatedReviews` and `reviews`; `windowLayers` and `WindowPullRequest.SelectedLayer` in `delivery/window_facts.go`; `stackRun` and `lend` in `window.go` | Represented: `status` (open, closed or landed; `closePR`, `reopen` and a landing), `head`, `factsHead`, `headRef`, `baseRef`, `stack`, `stackKnown` and inherited ranks (`restack`, `failedRead(n, "stack", q)`, `stackRunValid`, `lendersOf`, `effectiveRanksWith`; "Stacks"); abstracted: every trunk is `TRUNK`, the default branch `main`, `draft` is constant false (`initialPR`, no action changes it), and `stackKnown` is one Boolean a push keeps, where the code requires a stack read at the same head and base (`windowPullRequest` in `delivery/window_snapshot.go`); left out: the separate head-row source, `updatedAt` ordering (row "Pull-request event order"), queued drafts, draft refusal, a fork's head branch (`isCrossRepository`) and the choice of one layer per branch (`windowLayers`; "Stacks", "Not bound") |
| Head-repair attribution inputs (consumed) | `WindowReconcile.headRow` and `readLinkedHeads` call `Attributor.refreshPullRequestHead` (`delivery/window_reconcile.go`); `freshPullRequestHead` and `readPullRequestHead` read the pull request from GitHub with the repository's token, and `attributePayload` hands its title, body, URL and head branch (`payloadFacts`) and its head repository (`headRepositoryOf`) to `attributeHead` (`delivery/pull_request_heads.go`); only where those name no candidate and the head is in the pull request's own repository does `attributeHead` read the commit messages, in commit order; `headAttribution` resolves the candidates against Dispatch's issues, their external links (`issue_external_links`) and the server's repository-resolution rule (`resolveAttributionCandidates`, `refs.IssueRepoTerms`); the five ranked sources are the issue whose external link is the pull request's URL, an issue whose external link is a GitHub issue the body cites, a key in the head branch, a key in the title or body (title first) and a key in the commit messages, with `Dispatch:` trailer keys first in the last two, and the walk stops at the first source that names an issue Dispatch holds (`delivery/attribution.go`) | Left out: the model derives no attribution; `changeIssue`, Dispatch's own record, gives a request an issue of a chosen project or none in both copies of the facts (`relinked`), so no title, body, branch, citation, commit message or repository resolution is a model input ("Issue link and project") |
| Head-row and issue-attribution writes (emitted) | `WindowReconcile.headRow` and `readLinkedHeads` call `Attributor.refreshPullRequestHead` (`delivery/window_reconcile.go`); `freshPullRequestHead` and `upsertHeadUnderCanonicalName` reach `UpsertPullRequestHead`, which writes or repairs `pull_request_heads`, head and branch facts, state and issue attribution, and, when a complete attribution changes the issue and a broker is present, appends an `issue.pull_request_attribution_changed` event (actor `system/delivery-attribution`) on the issue left and on the issue reached and publishes them after its commit (`delivery/pull_request_heads.go`); each append is `Broker.QueueAppend` (`writeHeadAttributionAndLinkRead`), whose one statement inserts the `events` row and updates that issue's `last_seq`, `last_event_at`, `last_event_at_seq` and `updated_at` (`events/broker.go`), and the `events_notify` trigger then signals `dispatch_events` (migration `0107_events_notify`); `WindowReconcile.answerLinkRead` ends answered `pull_request_link_reads` generations and wakes the evaluator, or delays an unanswered generation | Abstracted: `reconcile` copies GitHub's current facts to `recorded`, with `status`, `head`, `headRef`, `baseRef` and `rank.issueKey` in each facts copy; left out: the separate head-row write, attribution, its Dispatch events and their issue-row effects, link-read generations, repair races and notifications ("Events and the reconcile are coarser than the code", "Issue link and project") |
| Base-conflict observation (consumed) | `windowPullSelection` reads `mergeable`; `WindowReconcile.writePull` records `CONFLICTING` as `conflicting_head` and `conflicting_base_ref`, clears them on `MERGEABLE`, and keeps the old answer on `UNKNOWN` or no answer (`delivery/window_reconcile.go`); `windowPullRequestsQuery` accepts the pair only at its own head and base as `WindowFacts.Conflicting` (`delivery/window_facts.go`), and `windowPullRequest` copies it to `PullRequest.Conflicting` (`delivery/window_snapshot.go`) | Represented: per-head `baseConflict`, `changeBaseConflict`, push reuse at an occupied head and reset at a fresh head; abstracted: the answer belongs to the head alone and survives `restack`, not to a head/base pair; left out: the unknown/no-answer observation and the production head/base scope ("Record coverage and gaps", `ConflictKey` / `Answers`) |
| Explicit unread state and readiness (consumed) | `writeWindowFacts` creates rows with `UnreadState` (`delivery/window_facts.go`); `WindowReconcile.readDirect` marks a missing direct answer through `markUnread` (`delivery/window_reconcile.go`); `windowPullRequest` supplies `UnreadState` for an absent facts row (`delivery/window_snapshot.go`); `Ready` and `approvalReadiness` in `ready.go` read the queue, draft flag, head state, base conflict, mode-specific approval and required checks | Represented: `readiness` for queue membership, head mismatch, base conflict, review-mode approval and checks, with unread `reviews` and `checks`; abstracted: the rows in "State and definitions"; left out: explicit `UnreadState` at a matching head, because `environment` chooses no `state` kind for `failedRead`, draft refusal because `draft` stays false, check mode and unread queue places ("Not bound", "Record coverage and gaps") |
| Loader subject selection (consumed boundary) | `readWindow` applies `windowSubject` and adds the selected subjects' open chain layers (`delivery/window_facts.go`): review- or check-mode approval evidence, unread reviews or queue place, or queued membership, and either a repository not yet read, a default-branch base or trunk, or a stack not known at its head and base | Left out: the model has no loader and keeps all `PRS` in `Facts.prs`, so its reachable inputs are a superset on this selection axis; `modelSnapshot` maps every open model request without this filter (`model_replay_test.go`), and no binding is claimed for loader exclusions ("Not bound") |
| Repository and approval configuration (consumed) | `SnapshotInput` (`Repo`, `DefaultBranch`, `BaseSHA`, `RequiredChecks`, `ApprovalCheck`); `WindowReconcile.readRules`; `ApprovalCheck.CheckMode` | Abstracted: one repository, default branch `main`, symbolic base and readiness check `ci-ok`; represented: required-window applicability (`windowRequired`, `changeWindowRequired`, `enforcedCap`). Arbitrary check names, code-scanning tools and approval-check mode remain outside |
| Issue link and project (consumed) | `SnapshotPullRequest` (`IssueKey`, `CheckedAt`, `LinkReadOwed`), `IssueFacts` (`Ranked`, `Unread`, `Priority`) and `rankOf` in `snapshot.go`; `windowIssueKey` in `delivery/window_snapshot.go` | Represented: `DeliveryRank` (`hasIssue`, `issueKey`, `project`, `priority`, `boardRank`), `changeIssue` and `changeRank`; priority is retained data, not current policy. Abstracted: undecided links, owed link reads and absent Dispatch issues are distinct causes of `the Dispatch issue of #<n>`, represented by `issue`; a held issue with unread rank instead retains its named rank reason. Left out: link-read debt and external-link fallback (`windowIssueKey`); the ordinary missing/unread assembly tests establish no model binding |
| Canonical issue rank (consumed) | `deliveryrank.LoadEach` in `Attributor.LoadWindowSnapshot` reads every project's issue ranks in the database snapshot; `IssueFacts.Ranked` supplies `Ranked.Own` and `Ranked.Effective`; `CompareRank` uses both, and `compareEffective` only the latter | Represented: finite board and creation order, `blocks`, `finished` and rank uncertainty, resolved from raw model facts through `deliveryrank.RankEach`; abstracted: the instance's issue universe and immutable `CREATED`. Left out: SQL and visibility decisions, candidate/closure overflow, absent source records, and missing status, creation or link fields; the raw recorded-replay API preserves those as absent or unread but has no registered model comparison |
| Approval evidence (consumed) | `PullRequestReview` (`Reviewer`, `ReviewID`, `State`, `CommitSHA`, `SubmittedAt`) in `delivery/window_facts.go`, each reviewer's latest opinion returned by a writers-only read; `Approval` (`Reviewer`, `Commit`, `ReviewID`, `At`, `Proof`) in `model.go`; `Evaluator.carry`, `ProveCarry` and `CarryLookups.Answer` read `conflicts.ForwardMergeAnswer` for a pair at a base. `proveApprovals` carries a head approval directly or an earlier approval whose suffix has `BaseMergesOnly` or the older worker's `ForwardMergeOnly`. A resolving base merge needs no resolution read. An own commit or an own edit in an otherwise clean merge refuses carry. A missing proof is unread | Represented: `approvals`, `carriedFrom`, `approve`, `dismiss` and unread `reviews`; `resolvedFrom` is construction metadata only. The model projects reviewers and repeated approvals to a set of approved commits and dismissal removes all approvals at once. The carry replay separately compares raw standing reviewer identities and commits and derives code proofs through the real worker. Submission time, writer authority, historical review reads, the first-approved boundary and a missing worker answer remain outside the model |
| Required-check observations and their order (consumed) | `reduceWindowChecks`, `windowCheckRuns`, `mergeWindowStatuses` and `windowCheckResults` in `delivery/window_checks.go`: check-run ids, a settlement's generation and snapshot, incomplete and mixed observations, cancelled runs, and commit statuses ordered by each context's `created_at`; `ChecksHead`, `FailedChecks`, `PassedChecks` and `RunningChecks` of `PullRequest` | Represented: `checksHead` and `checkResults` (passed, failed, running or missing), `reportChecks` and `checks`, and the unread fact `checks`; abstracted: an event writes GitHub's current result of every required check at the head, so no older or mixed observation reaches Dispatch's records, and a cancelled run, which the code counts as failed (`windowCheckResults`), has no result of its own; left out: run ids, generations, snapshots and the order of statuses |
| Authoritative queue observations (consumed) | `WindowReconcile.readQueue` and `recordWindowQueue` in `delivery/window_queue.go`; `QueueEntry` (`Number`, `Position`, `Head`, `Group`, `State`, `AgainstHeld`), `PullRequest.QueueHead`, `PullRequest.QueueStay` and `UnreadQueue` in `model.go`; `Snapshot.Queue` and `Snapshot.QueueUnread`; `SnapshotInput.QueueReadAt`, `BuildSnapshot` and `queueDisorder` | Represented: `queued`, GitHub's `queue`, and `readQueueMembership`; abstracted: a delivered queue event includes the whole-queue read it asks for, where the code records a queue move that only a later read answers (`readQueue`); left out: the recorded queue with its entries' states, positions and groups, the queue read's own age, a missing, old, torn or contradicted read, an entry with no pull request, `AgainstHeld`, the pending queue move, `QueueHead` and `QueueStay` ("The window's inputs, Dispatch's records and a lost event", "The queue cap and the read gap", "Record coverage and gaps") |
| Conflict-worker observations (consumed) | `ConflictKey{Base, Below, Head, Protected}` and `Answers` in `window.go`; `conflicts.Answer` (`Verdict`, which is `clean`, `conflict`, `change_conflicts_base` or `error`; `Files`; `Method`); `Evaluator.ask` and `staleStack` | Represented: `conflicts` at `base` over pairs of (change head, protected head), `unreadConflicts` (`failedRead(n, "conflict", q)`), and the answers that a push or `mainMoves` chooses from `CATALOG`; left out: `Below` ("Stacks"), the conflict's file list (`Holder.Files`), the answer `change_conflicts_base` with its verdict `ConflictsWithBase`, the worker's method (an answer of another `conflicts.MethodVersion` is no answer), and an answer that a stack is not up to date (`staleStack`, `the stack of #<n>, not up to date`) |
| Publication and pass records (consumed) | `merge_window_verdicts` (`readVerdicts` and `verdictRow` in `evaluator.go`: run id, conclusion, title, summary hash, confirmation, post time), `merge_window_post_attempts` (`observePublications`, `latestPublication`) and `merge_window_passes` (`readPass` and `passState` in `evaluator_state.go`: completed and pending input fingerprints, retry times, failures, `watched_at`); `Snapshot.Published`; the hosted latest-check observation, which GitHub's `filter=latest` orders by `completed_at`, not by create id (`latestPublication` in `evaluator_state.go`) | Represented: `posted`, a post with its facts and verdict at each head, and `pending`, an evaluation owed; abstracted: `everRead` and `readAge` stand for the age of a never-read repository from `watched_at`, and one atomic step computes and posts a pass, which no failure interrupts ("The window's inputs, Dispatch's records and a lost event"); left out: run identity, confirmation and text, post attempts and their observation, completion-ordered hosted latest-check precedence, input fingerprints and retry times, and `Snapshot.Published`. Current passes read no project rank setting |
| Derived stack-lending ledger (emitted) | `window.stackLending` selects raw lower/lender issue and pull-request identities and the lender's current stack from eligible ready upper-layer sources; `storeStackLending` replaces `merge_window_stack_lending` rows, with completion time, inside `Evaluator.finishPass`'s completed-pass transaction. A complete empty pass clears the rows; failed or incomplete passes retain the last completed rows | Left out: no model field or replay comparison observes the ledger, its identities, completion time or transaction outcome. `lendersOf` and `effectiveRanksWith` model native lending's rank effect, not this persisted report or another reader's resolution of its raw links |
| Verdict kinds (emitted) | `VerdictKind` in `window.go`: `Free`, `Queued`, `ConflictsWithBase`, `MergeGroup`, `Held`, `NotJudged`, `GivesWay`, `WaitsForCap` and `WaitsForLayer`; `mergeGroupVerdict` in `checkrun.go` | Represented: seven kinds (`free`, `queued`, `held`, `not-judged`, `gives-way`, `waits-for-cap`, `waits-for-layer`), the only ones that the trace contract's vocabulary lists; left out: `ConflictsWithBase`, which `judge` gives where the worker answers `change_conflicts_base` and nothing holds the request or is unread, and `MergeGroup`, the success check that `Evaluate` gives the head of each open merge group (`Snapshot.MergeGroups`), whose queued pull requests land (`HeadVerdict` in "Record coverage and gaps") |
| Check-run effects (emitted) | `render` in `window.go`; `PullRequestVerdict.Line`; `headTitle`, `summary`, `line` and `heldSentence` in `checkrun.go`; `planPosts`, `installationOrder`, `publish`, `patch` and `post` in `evaluator.go`, within `PostsPerMinute` and `PostsPerHour`; `Evaluator.post` sets `ExternalID` to the head, and `Client.CreateCheckRun` in `githubapp/check_run.go` emits `status="completed"` and `completed_at` from its clock's current time in UTC, formatted as RFC3339; `Client.UpdateCheckRunOutput` replaces only the run's output title and summary by PATCH | Represented: one post for each head (`posted`) with its members' verdicts and its conclusion (`passes`), which `evaluateWith` writes; abstracted: each post is written whole in the step that computes it; left out: create versus output-only patch, queue-stay and cap-kept runs, withheld publication and no new success after a failed publication observation, publication order and rate, full rendered `Line`, titles and summaries, `ExternalID`, `status` and `completed_at` ("Record coverage and gaps"); the census names the limited title-kind, holder-number and readiness-text comparisons |
| Admission list (emitted) | `Evaluation.Admissions` and `Admission` (`Number`, `Head`, `Kind`, `Reason`, `Rank`, `Readiness`, `Since`) in `window.go`, in the cap's order of places while places are short (`admit` and `admission` in `queuecap.go`); the pass's log line (`admissionLog` in `evaluator.go`) | Left out of the state ("The queue cap and the read gap"); the verdict replay compares it with the places the model's cap gives (`compareAdmissions`, "Trace contract for the Go replays") |
| The queue's tail plan (emitted) | `TailRemovals` and `TailPlan` (`Refused`; `Remove`, tail first; `Building`, front first) in `tail.go`; `ReadWindowTail` and `WindowTail` (`QueueReadAt`, `GitHubReadAt`, `MadeAt`, `QueueEntries`, `QueueCap`, and `TailEntry` with `Place`, `Number`, `Head`, `Group`, `State` and `AgainstHeld`) in `delivery/window_tail.go`, which `envoy-dispatch merge-window-tail` prints and `GET /api/v1/merge-window/repos/{owner}/{name}/tail` answers; the plan writes nothing and dequeues nothing, and a role dequeues what it lists | Abstracted: `removeTail` is the plan and the role's dequeue of each entry it lists, in one step (`tailBehindBuilds`, `tailRemovalAllowed`, `tailPending`; `lastExit` with cause `window-tail` and actor `window`), and an entry is built where it is one of the queue's first `groups.length()` entries ("The queue cap and the read gap"); left out: the refusal reasons, each entry's state, position, group and `AgainstHeld`, the read and plan times, and which role reads the plan and when ("Not bound, and so no implementation proof") |
| Approval-check reads and their debt (consumed) | `askWindowApprovalCheckRead` in `delivery/window_facts.go`: a settlement that names a run of the check records its id as `approval_check_asked` and the time as `approval_check_asked_at`, and notifies `MergeWindowRefreshChannel`; `WindowFacts.approvalCheckAnswered` (`approval_check_answered`, the greatest run id a read answered, which `WindowReconcile.writePull` raises); `windowApprovalCheck` and `windowApprovalCheckOvertaken`; `WindowReconcile.answerApprovalCheckAsks` in `delivery/window_reconcile.go`, which ends an ask that no read answered and marks the check unread | Left out with the approval-check mode (the approval-check mode gap in "Record coverage and gaps"): the model has no approval check, so it has none of its asks, answered ids or overtaken runs; in the code a stored run that the head's checks overtake, and an ask that no read answered, are the unread fact `approval_check` |
| Closed read beside an open head row (consumed) | `closed_head`, which `WindowReconcile.writePull` records where a read answers the pull request closed or merged and clears where one answers it open, and which a newer open envelope clears (`recordWindowPullRequestEvent`); `WindowPullRequest.closedRead` (`closed_head` at the facts' head) in `delivery/window_facts.go`, which keeps the pull request out of every chain (`windowLayers`) while its head row stays open | Left out: each copy of the model's facts holds one `status`, the reconcile that reads a close writes it into Dispatch's records too (`readGitHub`), and no state holds an open head row beside a closed read |
| Pull-request event order (consumed) | `recordWindowPullRequestEvent` in `delivery/window_facts.go`: an envelope whose GitHub `updated_at` is older than the newest event or read applied (`event_at`) writes no head, draft, fork or stack fact, and only a newer open envelope clears `closed_head`; `WindowReconcile.writePull` raises `event_at` too | Abstracted: the model records each delivered event in the step that makes it ("Events and the reconcile are coarser than the code", delivery delay), so no older envelope arrives after a newer one; left out: `event_at` and the order of GitHub's envelopes |
| Merge-group records (consumed) | `recordWindowMergeGroup` in `delivery/window_facts.go`: `checks_requested` records a group, and `destroyed` sets `destroyed_at`, kept so that a late `checks_requested` or an older queue read reopens no group; `WindowReconcile.readQueue` records each entry's group, marks destroyed a group that no entry heads an hour after it was recorded, and deletes a destroyed one after `windowReplayHorizon`; `readWindow` reads the open groups (`destroyed_at` null) as `Snapshot.MergeGroups` | Represented: GitHub's built groups, `groups` (`build`, `groupResult`, `mergeGroup`, `ejectGroup`); left out: the window's records of them, their destruction and its kept `destroyed_at`, and the `MergeGroup` verdict each open group gets (row "Verdict kinds (emitted)") |
| Installation and check token (consumed) | `Evaluator.installations` in `evaluator.go` groups the repositories by their App installation (a live check token's scope, a scoped mint error, or `RepositoryInstallation`); `mintCheckToken`, `boundMintFailure` and `renew` mint or hold the check-write token; `Evaluator.pass` leaves failures and merge-group acknowledgements eligible for creates and patches where an installation's repository is unread, is held without a token, or planned nothing, while deferring ordinary non-failure posts (`publication.deferSuccesses`); `Evaluator.judge` separately obtains the worker's repository-scoped contents-read token through `repoToken` and `GitHub.RepositoryContentsToken`, and passes it to `carry` and `ask`, which send no forward-merge or conflict request without it | Left out: the model has one repository, no installation or token, and each evaluation posts what it computes; no model replay compares an installation deferral or a missing contents-read token |
| Shared GitHub rate-limit ledger (consumed and emitted) | Dispatch builds the shared GitHub client with `WithLimits` over its store (`api/server.go`), and supplies it to the reconcile and evaluator; before a query, `Client.GraphQL` checks the App's GraphQL scope and the token's installation GraphQL scope, then `send` also checks the token's installation scope (`githubapp/client.go`); the window's REST requests likewise pass through `send` and `keepAnsweredLimit` (`requestVia`), including check-run creates, output updates and publication reads, while the evaluator's account query uses `GraphQL` and token mints use the App-scoped REST request path (`githubapp/client.go`, `githubapp/contents_token.go`); a named scope's active wait returns a held limit without sending; primary GraphQL limits use the installation GraphQL scope (the App's GraphQL scope if the installation is unknown), secondary limits on a known installation use its installation scope and `Strike` (`strikes`, `struck_at`), and REST limits use `Record` under their request scope (`githubapp/ratelimit/ratelimit.go`); a held check-write limit releases the unsent reservation and stops that repository's posting until its wait ends (`Evaluator.post` in `evaluator.go`) | Left out: the model has no GitHub request, scope, wait, strike or cross-process rate-limit ledger |
| Standing review dismissals (consumed) | `recordWindowReview` in `delivery/window_facts.go` marks the named standing review dismissed, directly by review id where the event lacks a reviewer/time key, or through `writeWindowReview`'s per-reviewer ordering otherwise; `WindowReconcile.readPull` reads current writers' opinions and `writePull` replaces non-dismissed rows after a complete review read | Abstracted: `approve` adds approved commits and `dismiss` clears `approvals`, `carriedFrom` and `resolvedFrom`. The sequence replay compares standing approval commits; `TestWindowCarryAgreesWithTheModel` also compares raw standing reviewer identities/commits and the readiness derived after dismissal and a new approval (`dismissalClearsCarry`). Individual-review ordering, partial reads and write fences remain gaps |
| Default-branch push fence (consumed) | `recordWindowPush` in `delivery/window_facts.go` consumes `ref`, `before` and `after`, and writes `base_sha=after` only for the default-branch ref when the stored base equals a nonempty `before`; `WindowReconcile.repository` preserves a push during its complete read by replacing the base only while it still equals the base read before the pass | Abstracted: `Facts.base` is a symbolic version, `mainMoves` advances it by one and records the new version if the event is delivered, and `reconcile` copies the current facts; left out: branch-ref matching, predecessor SHA matching and the reconcile's intervening-push comparison, since delivered events and complete reads are atomic ("Events and the reconcile are coarser than the code") |

### What the window's intake and reconcile consume and write

Each row below names one GitHub event kind the window's intake reads (`recordWindowFields` in `delivery/window_facts.go`), one wake of the evaluator or the reconcile, or one Dispatch table the reconcile (`WindowReconcile`) and its synchronous callees write.
The last column says whether the model represents it, abstracts it or leaves it out; the rows of the table above hold the detail.

| Input, wake or write | Where the code holds it | In the model |
| --- | --- | --- |
| Kind `pr` (consumed) | GitHub's `pull_request` webhooks publish kind `pr` (`githubEventKinds` in `internal/contracts/normalize.go`); `recordWindowPullRequestEvent` writes the head, the draft flag (also from `ready_for_review` and `converted_to_draft`), the fork flag and a stack the listener read (`stack_read`), and makes `enqueued`, `dequeued`, a push of a row held as queued and a changed base a queue-read request that notifies `dispatch_merge_window_refresh` | Represented: `push`, `closePR`, `reopen`, `restack` and the queue's entries and exits; abstracted and left out as rows "Pull-request state and stack", "Pull-request event order" and "Authoritative queue observations" say |
| Kind `review` (consumed) | GitHub's `pull_request_review` webhooks publish kind `review`; `recordWindowReview` keeps `submitted` with state `APPROVED` or `CHANGES_REQUESTED` and a named author, and `dismissed`, and ignores every other action and state | Represented: `approve` and `dismiss`; abstracted as row "Approval evidence" says: `dismiss` removes every approval at once, where the code keeps each reviewer's latest opinion |
| Kind `checks` (consumed) | GitHub's `check_run` and `check_suite` webhooks publish no window envelope: the webhook handler records them in the listener's CI records (`GithubCIObservations`, `RecordSuite` and `Record` in `internal/webhook/github.go`), and the summary loop publishes one settled `checks` envelope on `pr.<n>.checks` for each commit whose suites and check runs are done (`settlementEnvelope` in `internal/cistore/loop.go`), which `recordWindowChecks` writes | Represented: `reportChecks` and its settlement `checks`; abstracted and left out as row "Required-check observations and their order" says |
| Kind `merge_group` (consumed) | GitHub's `merge_group` webhooks publish kind `merge_group` only for `checks_requested` and `destroyed` (`internal/contracts/normalize.go`); `recordWindowMergeGroup` records the group or marks it destroyed | Left out as row "Merge-group records" says; GitHub's groups are `groups` |
| Kind `push` (consumed) | GitHub's `push` webhooks publish kind `push`; `recordWindowPush` moves `merge_window_repositories.base_sha` to `after` only for the default branch's ref and only from a stored base equal to a nonempty `before` | Abstracted as row "Default-branch push fence" says (`mainMoves`) |
| Kind `workflow` (no window input) | GitHub's `workflow_run` webhooks publish kind `workflow`, which the shared intake routes (`Intake.route` in `delivery/intake.go`), but `recordWindowFields` has no `workflow` case and records nothing | None: the model has no workflow input |
| Evaluator wake (consumed) | The evaluator wakes on `dispatch_merge_window` (`mergewindow.MergeWindowChannel`), signaled by facts writes, `WindowReconcile.headRow`, `answerLinkRead` (`delivery/window_reconcile.go`) and link-read generation writes (`incompleteWindowAttribution`, `linkedReadsOwed`, `oweWindowReads`, `stampRefusedWindowHead` in `delivery/pull_request_heads.go`), and on `dispatch_events` (`api.EventsChannel`), which `events_notify` signals once for each statement inserting events, whatever their type (`cmd/dispatch/startup_wakes.go`; migration `0107_events_notify`) | Abstracted: delivered events (`record`), group results and `reconcileWith` set `pending`, an evaluation owed, and weak fairness of `evaluate` runs it ("Bounds and fairness"); channels and duplicate wakes are left out |
| Reconcile wake (consumed) | The reconcile's runner alone takes `dispatch_merge_window_refresh` (`delivery.MergeWindowRefreshChannel`; `cmd/dispatch/startup_github_loops.go`), and a wake runs `Refresh`, which reads only what events left due: the direct reads of approvals and approval-check asks, the merge queue where a queue move waits, and the owed issue-link reads; the complete pass runs every `WindowReconcileInterval` (`WindowReconcile.Run` and `Refresh` in `delivery/window_reconcile.go`) | Abstracted: `reconcile` is one atomic complete read ("One reconcile" in "Events and the reconcile are coarser than the code"); refreshes and the interval are left out |
| `pull_request_window_facts` (written) | `writePull`, `markUnread`, `markReviewsUnread`, `markApprovalsUnread` and the approval-check asks in `delivery/window_reconcile.go`; `readQueue` writes queue places and, when its read fails, marks queued or pending-move rows unread and sets `queue_retry_at` (`delivery/window_queue.go`) | Abstracted: `recorded.prs` and its unread facts; stopped-refresh approval marks, unread queue places, fences, asks and retry times are left out |
| `pull_request_reviews` (written) | `writePull` deletes the stored opinions other than dismissals when it read the reviews whole, and writes each opinion the read returned with write access (`writeWindowReview` in `delivery/window_facts.go`) | Abstracted: `recorded`'s `approvals` (row "Approval evidence") |
| `pull_request_window_checks` (written) | `readChecks` records the CI record's view of a head (`recordWindowObservation` in `delivery/window_checks.go`), or marks that head's checks unread where the record cannot be read; the complete pass deletes old rows of heads no open pull request has (`delivery/window_reconcile.go`) | Abstracted: `recorded`'s `checksHead`, `checkResults` and the unread fact `checks` |
| `merge_window_queues` (written) | `recordWindowQueue` stores the read's start and the ordered entries (`delivery/window_queue.go`) | Left out (row "Authoritative queue observations") |
| `merge_window_merge_groups` (written) | `readQueue` records each entry's group, marks destroyed a group no entry heads, and deletes old destroyed rows (`delivery/window_queue.go`) | Left out (row "Merge-group records") |
| `merge_window_repositories` (written) | `WindowReconcile.repository` writes default branch, required checks, complete-read time and fenced base | Abstracted: `readAge`, `everRead`, `base` and `windowRequired`; the cap-tail replay reads actual recorded required checks after reconcile |
| `pull_request_heads` (written) | `UpsertPullRequestHead` and `upsertHeadUnderCanonicalName`, reached from `headRow` and `readLinkedHeads`; stamp-only reads call `MarkPullRequestHeadChecked` or `stampRefusedWindowHead` to write `checked_at` and `attribution_rule`, while `oweWindowReads` calls `leaveHeadsUnread` to clear `checked_at` on open or merged rows when an attribution was overtaken (`freshPullRequestHead`, `leaveUnreadIfOvertaken` in `delivery/pull_request_heads.go`) | Left out: separate head rows, repair and checked/unread stamps (row "Head-row and issue-attribution writes") |
| `pull_request_link_reads` (written) | `answerLinkRead` deletes or delays a generation and `parkLinkReads` parks reads with no open or merged head (`delivery/window_reconcile.go`); the head write unparks a linked read (`writeHeadAttributionAndLinkRead`), incomplete attribution creates or renews a generation (`incompleteWindowAttribution`), overtaken attribution owes a new generation (`oweWindowReads`, `linkedReadsOwed`), and a refused read of an open unattributed head can create or renew one too (`stampRefusedWindowHead` in `delivery/pull_request_heads.go`); generation writes notify the evaluator, and `linkedReadsOwed` also wakes the repository's refresh | Left out: generations, their creation and renewal, stamps, delays and notifications |
| `branch_commits` (written) | A head write of a merged pull request records its merge commit as on its base branch (`seedsBranch`; `writeBranchCommit` in `delivery/branch.go`) | Left out |
| `events` and `issues` (written) | Attribution moves, through `Broker.QueueAppend` (row "Head-row and issue-attribution writes") | Left out |
| `duty_passes` (written) | The periodic pass records the period it served (`duty.Exclusive`, `recordPassOn`); a refresh passes period 0 and records nothing (`internal/dispatch/duty/exclusive.go`) | Left out |
| `github_rate_limits` (written) | The GitHub client's `Record` and `Strike` (row "Shared GitHub rate-limit ledger") | Left out |

The reconcile's context carries no delivery id: the intake attaches one by calling `withDeliveryID` (`delivery/intake.go`), defined in `delivery/applied_deliveries.go`, so `claimEffect` in that file writes no `applied_deliveries` row for reconcile writes.

## Trace contract for the Go replays

The Go replays use `modelreplay.Quint(t).Run(t, modelreplay.RunOptions{...})` and `modelreplay.Replay` from `packages/envoy/modelreplay`, as the [lock test](../../../packages/envoy/modelreplay/fixturelock/lock_test.go) does. They read the saved race with `modelreplay.ReadITF`. They must call the window's own code (`Evaluate`, `Needed`, the harness's `Pass`, `Reconcile` and queue calls) and never a copy of the rule.

- **Sources.** The full sample's `RunOptions.Main` remains `tests/models/merge-window/merge_window_checks.qnt`.
  The verdict replay's 29 modules are separate sibling `.qnt` files in `packages/envoy/internal/dispatch/mergewindow/testdata/`.
  `modelScenarioFiles` maps every module to its main source: the 27 scripted scenarios, `conflictOnlyWindow` and `modelStart`.
  `replayModelScenario` uses that lookup for both the complete verdict comparison and the standalone stack-join comparison.
  `modelSampled` uses `conflict_only_window.qnt`; `modelStartControl` uses `model_start.qnt` for the saved race.
  Module bodies, relative imports, declaration/action/choice order and leading semantic comments are unchanged.
  The former `model_scenarios.qnt` is removed, with no forwarding file, generated source or second monolithic copy.
  The 64-trace sample retains seed 6540, 64 samples and 30 steps; the full sample, saved race, captured trace and carry/sequence callers of `scriptedTrace` are unchanged.
  Source isolation reduces the unrelated instances each Quint call parses; it adds no cache or scheduling change.
  The existing `modelreplay` source-list memo remains shared across run options and modules of one main source.
  - `Module: "merge_window_full"` samples the full model (init `init`, step `step`).
  - `Module: "merge_window_checks"` samples the fifteen fixtures. Its traces reach holds by an entry already in the queue at equal rank (for example `close-holder`, 3 held by the queued 2), the cap's waits, the tail removal, the give-way and both readiness-fault states.
  - `RunOptions` names no init or step, so the directed race is the saved file `traces/accepted-race.itf.json`, not a run.
    The saved file was written on 2026-12-06 from the repository root by `quint run tests/models/merge-window/merge_window_checks.qnt --main=merge_window_full --step=lostEnqueueStep --backend=rust --n-threads=1 --seed=6540 --max-samples=1 --max-steps=2 --mbt --invariant=noRace --out-itf=tests/models/merge-window/traces/accepted-race.itf.json`, then formatted by the repository's pinned Biome (`biome format --write` on that file).
    That call reported the `noRace` violation, with the states `init`, `lostEnqueueStep(n=1, delivered=false)` and `lostEnqueueStep(n=2, delivered=true)`, and a final state with `raceEntry=true` and `badEntry=false`. The same call with `--max-steps=1` finds no violation, and so does the full step (`--step` left out) with 2,000 samples of one step: the race takes two transitions, as `noRaceInOneTransition` and the `race-depth-one` row state.
    It writes a replay fixture and is no check. It holds the record shapes of this revision, the queue cap's and the read gap's fields among them.
    The readiness schema migration added `baseConflict: false`, empty `resolvedFrom` sets and the zero `base-conflict` counter. The version 41 migration drops `rankOrder` from every facts record and removes the obsolete `order` nondeterministic pick. Each rank gains empty `blocks` and `finished: false`; each pull request's empty `failedChecks` becomes `checkResults` with `ci-ok` passed. The zero `blocking` counter is added. Issue ACME-1 moves from board U to B, matching the new start and preserving its former precedence without priority ordering. All three states, actions, remaining choices, heads, queue transitions, verdicts and bounds are preserved; the archived original is untouched.
- **Variables.** The ITF state variable is `merge_window_full::W::state` or `merge_window_checks::W::state`, with `transitions`, and `envSlice` for the fixtures. Its record fields are those of `State` in `merge_window.qnt`:
  - `facts` and `recorded`: `Facts`, with `prs`, `conflicts`, `unreadConflicts`, `base`, configured `queueCap`, Boolean `windowRequired`, `readAge` and `everRead`. The cap is in force only while `windowRequired` is true; no decoder defaults a missing required-window field.
    Each rank also records `blocks` (the issue keys whose `blocked_by` names this issue as a start prerequisite) and `finished`.
    `modelSnapshot` includes the issues of closed and landed requests, inverts `blocks` into each dependent's raw `deliveryrank.Fact.BlockedBy`, maps `finished` to issue status independently of pull-request status, and supplies immutable creation times before calling `deliveryrank.RankEach`.
    It preserves rank and dependency unread categories after resolution; no failed `blocked-by` read becomes a known own rank.
    Each pull request also records `baseConflict` (Boolean), `carriedFrom` (base-merge ancestors), `resolvedFrom` (the subset whose suffix includes a conflict resolution, retained as metadata) and `checkResults` (each required check's result at `checksHead`: `passed`, `failed`, `running` or `missing`; the code's `FailedChecks` are the failed ones). No decoder defaults a missing field.
  - `posted`: a map from head to `Posted`, which is `present`, `head`, `facts`, and `verdict` (`members`, a map from number to `PullRequestVerdict` with `number`, `kind`, `holders`, `unread`, `wait` (`length`, `cap`, `above`: the code's `Wait`, `CapWait{Length, Cap, Above}`) and `lowerLayer` (the code's `LowerLayer`), and `passes`);
    Production `CapWait` also carries `Taken`, `Given` and `Needed` for rendered summary text.
    They have no fields in this trace and are named display gaps deliberately not compared by `codeView` ("Not bound").
    The code's check run also carries `ExternalID`, which `Evaluator.post` sets to the head, and `status="completed"` with `completed_at` set to the current UTC time by `Client.CreateCheckRun` in `githubapp/check_run.go`.
    Here a post is keyed by its `head` and has none of those publication fields.
    Hosted latest-check precedence follows completion time rather than create id (`latestPublication` in `evaluator_state.go`), which this atomic posting model leaves out.
  - `queue`, `groups`, `pending`, `ownPush`, `counts` (including `base-conflict`, `cap`, `gap` and `window-required`), `lastExit`, `tailPending`, `capStarted` (first enforcement already occurred), and the existing flags `entered`, `wasHeld`, `freed`, `landed`, `stackLanded`, `badEntry`, `raceEntry` and `badWindowExit`.
  - Kinds are `free`, `held`, `not-judged`, `queued`, `waits-for-cap` (the code's `WaitsForCap`), `waits-for-layer` (`WaitsForLayer`) and `gives-way` (`GivesWay`).
    These are the model's seven kinds alone: the code's `ConflictsWithBase` and `MergeGroup` have no kind here ("Interface to a larger system model").
    The unread fact of a repository that gives way or was never read is `repository` (the code's `GitHub not read since <time>` and `GitHub not read yet`).
  - Replay modules beside the window's package record `rankControl`, the rank control: a presence flag, source `facts`, and the model's head verdicts under four rules (`rankControlAt`): `code`, the historical comparator (`CODE_RANK`: priority first, two projects' issues of one priority equal, two issues at one board place equal, no `blocked_by` rule); `oneOrder`, the same with one board order across projects; `ownBoard`, the model's rule (`RANK_RULE`) without its `blocked_by` rule and with two issues at one board place equal; and `ownRank`, the model's rule without its `blocked_by` rule. `rankControlOf` computes this control for `evaluationFacts` before an action. The Go replay uses it only when its source facts equal the facts in the posts being compared. Stale posts retain the last matching control. The saved race takes its control from the model's start, with the same source-facts check. These controls do not select current production policy.
- **Actions** (`mbt::actionTaken`), with their picks (`mbt::nondetPicks`):
  - environment actions, each with `delivered`: `approve`, `dismiss`, `reportChecks` (`result`), `push` (`forward`, `nextHead`, `edges`), `changeRank` (`priority`, `board`), `changeIssue` (`hasIssue`, `project`), `changeBlocking` (`q`, `finished`), `closePR`, `reopen`, `failedRead` (`kind`, `q`), `restack` (`base`, `stack`), `removeByPerson`, `mainMoves` (`edges`), `configureCap` (`c`) and `readGap`. All but `mainMoves`, `configureCap` and `readGap` also pick `n`. `changeBlocking(n, q, finished)` is the change of a `blocked_by` link (R19): `n`'s issue becomes a start prerequisite of `q`'s alone (of none when `q` is `n`), and `finished` is whether `n`'s issue is finished; it is Dispatch's record, always delivered. `configureCap` is the repository's cap setting (`QueueCaps`, from `DISPATCH_MERGE_WINDOW_QUEUE_CAPS`); `readGap` is time passing with no complete read, the replay's clock moving `GitHubReadBound` past `ReadAt` in two steps (at the bound, then past it).
    `push` also picks `resolved` (only a forward merge may resolve a conflict); `changeBaseConflict` picks `n`, `conflicted` and `delivered`.
    `changeWindowRequired` picks `required` (the cap-tail vocabulary encodes it as `n == 1`) and represents a successful complete rule read, not a delivered webhook.
  - system actions: `evaluate`, `reconcile` (a complete read: it renews `ReadAt`), `enterAny` (`n`, `delivered`), `build`, `groupResult` (`index`), `mergeGroup` (`index`, `edges`, `delivered`), `ejectGroup` (`index`, `delivered`), `removeTail` (the tail removal: `TailRemovals` of the snapshot and the role's dequeue of each entry it lists, with the dequeue delivered), `stutter`, and `init`.
  - `groupResult` picks no result. Its result (`passed`, `failed` or `timed-out`) is read from the next state's `groups`.
  - Every environment action picks `delivered`, also one that ignores it.
  - The saved race's two steps are `lostEnqueueStep` (`n`, `delivered`).
- **Production fault controls** that the replays must catch, each a planted change in the Go code that makes its test fail, and each a planted fault of the manifest on the replay's Go property, which `go-tests` runs on a patched tree ("Planted faults"):
  - `TestVerdictAgreesWithTheModel`: `code-board-order-reversed` reverses board bytes only in `deliveryrank.Compare`; `boardOrderInProject` must report `kind=verdict reach=1 pr=4 head=4 model=held code=free`.
    `code-creation-key-swapped` swaps creation and key comparison order only in that canonical helper.
    Its four-request/eight-head `creationBeforeKey` script changes #3's issue to `ACME-10` in #2's project and adds conflict `(2,3)` while retaining `(3,2)`.
    Both requests retain equal priority and board place, current approvals and passing checks.
    The script requires #2 free and #3 held by #2, whose issue was created first despite its later key.
    Only `test=TestVerdictAgreesWithTheModel/creationBeforeKey kind=verdict reach=1 pr=2 head=2 model=free code=held` detects the swapped comparator.
    The historical rank control frees both, so that held verdict cannot become a known-rank allowance.
    The other verdict faults remain readiness from an approval alone (`code-approval-alone`) and readiness despite a base conflict (`code-base-conflict-ready`, caught by `baseConflictHolderCleared`).
    Both existing verdict parts require their own complete unpatched baseline before each fault comparison.
    A setup failure, panic, timeout, unrelated assertion or known rank failure detects nothing.
  - `TestWindowSequenceAgreesWithTheModel`: a reconcile pass whose body returns before it reads (`code-reconcile-returns-before-read`, in the delivery package's `window_reconcile.go`), and a window step that dequeues (`code-window-dequeues`).
  - `TestStackJoinAgreesWithTheModel`: `joinsStack` never joins a stack (`code-stack-join-skipped`), caught by the scripted run `sharedHeadStackJoin`, which is also part of the full verdict replay.
  - `TestWindowCapTailAndNeverReadAgreeWithTheModel`: a tail plan that includes an entry GitHub is building (`code-tail-removes-building`), a tail plan where no cap applies (`code-tail-ignores-cap`), an evaluator that never applies the cap (`code-cap-not-applied`), and one that never gives way at a head it never read (`code-never-read-no-give-way`), each caught by a state of the replay's own scripts or sample.
  - `TestWindowCarryAgreesWithTheModel`: `code-withhold-resolving-base-carry.patch` rejects a conflict-resolving base merge in `proveApprovals`; its intended disagreement is `test=TestWindowCarryAgreesWithTheModel/resolvingMergeCarriesApproval kind=readiness reach=1 pr=2 head=6 model=carried code=not-ready`. `code-carry-across-own-commit.patch` makes the real worker's `forwardMergeOnly` accept a one-parent descendant commit, while it still requires ancestry and so keeps the start's approvals outside each history refused; its intended disagreement is `test=TestWindowCarryAgreesWithTheModel/ownCommitDoesNotCarry kind=readiness reach=1 pr=2 head=6 model=refused code=ready`. Both run against the full comparison at fast and deep after that part's complete passing baseline. The baseline also checks the own-edit merge refusal, dismissal, maker reviews and current-head checks. A different assertion failure detects neither fault.
  - The queue rule's cases are compared through `Evaluate` on the traces above. This model defines no Go-side fault for the queue rule.
- **Known rank failures, not exclusions.** Every comparison runs. Only on a base where `rankProbe` does not find the canonical creation/key order can a raw difference matching the rank control's historical `code` verdict count as a known rank failure. Its cause (`rankCause`) is the first control change that changes the answer: cross-project ties (`oneOrder` differs from `code`), priority before board (`ownBoard` differs from `oneOrder`), equal-board ties (`ownRank` differs from `ownBoard`), or missing `blocked_by` inheritance or knowledge (none of those changes the historical answer). Agreements, known failures by gap, and unexpected differences have separate counts and a processed-comparison denominator. Known failures never count as agreements or satisfy agreement coverage minimums. The output states **full conformance: FAIL** while any remain; a Go PASS covers only the scoped behavior.
  The cap's order of entry is part of each rule of the control: every rule orders heads by effective rank, then own rank (`capBefore`), and a rule with no `blocked_by` rule ranks each source at its own rank, so there its own ranks order nothing its effective ranks leave equal. On a historical base that falls back to the number at equal effective rank, a matching `code` verdict is attributed to the first control rule that orders the heads: the equal-board tie (`capInheritedTieRankControlTest`) or the existing cross-project tie gap. No new gap or allowance counts it. Current production compares effective rank and then own rank, and the probe closes every historical allowance.
- **The allowance closes itself.** At run time `rankProbe` asks the base's `CompareRank` to order two issues of one project and priority at one board place.
  The probe uses reflection (`writeOwnRank`) for the historical and current `DeliveryRank` representations.
  It finds the one rank when the issue created first ranks above one with an earlier key, and of two created at one time the earlier key ranks above.
  Each replay logs the probe's answer.
  On a base with that order, as the current canonical `CompareRank` defines it, no difference is a known rank failure: `classify`, `compareAdmissions` and `compareSequenceEntry` reject the historical allowance, and `rankTally.allowance` rejects a tally that retains one.
  `TestKnownRankFailuresCloseOnTheOneRank` keeps both probe answers as controls.
  The `one-rank-restored-dependency-gap` production control keeps `CompareRank` canonical while removing inherited effective rank only from holds.
  The additional `one-rank-restored-old-comparator` production control restores priority-first, per-project, own-rank comparisons for ordering and holds while retaining the canonical creation-time/key tiebreak.
  Both controls leave `rankProbe` unchanged; its same-project, same-priority facts must still find creation-before-key and key fallback in both directions, keeping every known-failure allowance closed.
  The complete verdict comparison must reject both controls without an allowance ("Definition controls").
  The old `one-rank-tie-break` measurements below are historical, not a current procedure.
  `modelSnapshot` supplies each issue's immutable creation time as raw `deliveryrank.Fact.Own.CreatedAt`, and the sequence replay creates the issue at it (`Harness.IssueAt`).
- The shared comparator checks every member and the head conclusion. Conflict-holder numbers and unread categories are compared separately. It aggregates unexpected differences across the head and state, including those beside a known rank failure. The sequence replay also runs its dequeue, queue-content, Dispatch-record and no-evaluation-owed checks regardless of a known verdict failure, and continues each trace after that failure. `crossProjectRankGap` requires a later agreeing evaluation after the rank gap; the regression test proves that unrelated same-member, later-head, live queue and record errors still fail.
- **Independent verdict states.** The stateless verdict replay builds a fresh snapshot from each state's posted facts.
  After a semantic verdict, head-conclusion or admission-list difference, it continues comparing every later valid state.
  At the end it fails for each differing state and emits each original structured `model disagreement:` record with its original test, state, action, kind and facts, including directed `reach`.
  Only comparisons that agree earn agreement credit; the coverage minimums are unchanged.
  Malformed or unavailable input, structural comparison errors and evaluation errors still stop immediately, even beside a semantic difference.
  Differences collected from earlier states are reported when the replay exits, including after a fatal error.
  This continuation is local to the stateless verdict replay; generic `modelreplay.Replay` and stateful replay behavior are unchanged.
- **Entry after a known check refusal.** Before an `enter` step, `compareSequenceEntry` compares the actual latest check at that exact head with the preceding model post and its rank control over that post's recorded facts. The control comes from the model with the historical rank substituted, never from the code under test. A missing or malformed check, wrong head, missing or stale control, or unrelated kind/conclusion/holder difference fails. Continuation is allowed only when the model post permits entry and the whole parsed failing check equals that post's control for one of the four retained rank causes, on a base without the one board order.
  `sequenceCount.entryRefusals` counts and logs those refusals separately, with the scenario/trace, state, head, model verdict, actual check and matching control. They earn no agreement credit. `sequenceStep` then supplies the external queue input directed by the trace through the same `moveQueue` delivered/lost-event path. It changes no check, conclusion or evaluator output. This establishes neither that a real deployment would admit the request nor that it would refuse it. All later queue, dequeue, record and verdict assertions still run; full conformance stays FAIL.
  `TestSequenceEntryRankFailuresStaySeparate` uses the model's `priorityRankEntryRefusal` script to check exact classification and complete continuation through a later queued verdict. Missing/malformed/wrong-head checks, missing/stale controls and unrelated holder/conclusion changes must fail. Its live regression checks that the refusal gets no agreement credit, the actual check is unchanged, and a corrupted queue after the injected entry still fails. The existing sampler's seed, sample count, steps and listed actions are unchanged. Known cases remain separate, and every trace continues through them.
- **The queue cap, the read gap, the base conflict and readiness inputs are compared.**
  The shared decoder reads a cap, a read age, a repository never read, and the cap and give-way verdict fields: `waits-for-cap`, `waits-for-layer`, `gives-way`, `wait` and `lowerLayer`.
  `modelSnapshot` projects `windowRequired` into `SnapshotInput.RequiredChecks` before applying the configured `queueCap` through `QueueCaps.Apply`; it never accepts a lost cap as an uncapped comparison.
  The complete read and queue read began `readAge` gaps of `GitHubReadBound / READ_GAP` before the pass, so `now - ReadAt > GitHubReadBound` holds exactly past `READ_GAP`.
  A repository never read has no `ReadAt`; its `watched_at` is that age before the pass (`GiveWayUnreadSince`).
  Queue entries are the pull requests the facts hold queued.
  `ChecksHead`, `PassedChecks`, `RunningChecks` and `FailedChecks` come only from checks the model holds at the pull request's head.
  Checks read at another head, like `checksHead == 0`, supply no checks fact, as the loader joins the checks record on the head (`delivery/window_facts.go`).
  `modelSnapshot` maps raw issue status, creation and `blocked_by` facts through the same canonical resolver as the live loader, not through a precomputed effective-rank adapter.
  Issue facts include closed and landed requests, but only open requests become snapshot subjects.
  Unread source facts and dependency cycles remain unread; a failed `blocked-by` read is never replaced by a known own rank.
  `modelSnapshot` maps `baseConflict` to `Conflicting`. `Ready` reads it after the head's state and before the reviews, the approval carry and the checks; the model's `readiness` reads it before those too, and also before the head's state. No model action writes a facts head other than the head, so the replay never compares that last difference of order.
  The replay compares verdicts, including the cap's wait and lower layer. `modelKinds` and `modelWaitFields` map the names; the unread fact `repository` maps to `GitHub not read yet` or `GitHub not read since <time>`. `HeadVerdict.Kept` must be false because the model has no unread queue place. `compareAdmissions` checks the admission list against the pull requests the model's cap gives places, including their verdict kinds and no readiness time. For a head Not judged on rank alone, the model cannot say whether the cap judged it, so the list may hold all or none of its members, counted separately. A differing admission list counts as a known rank failure only when it matches the rank control's list. List order and text are not compared.
  The decoder has no readiness refusal.
  It decodes an approval behind a conflict-resolving merge and a required check running or missing at an approved unqueued head.
  The snapshot path supplies each `Approval.Proof` from the model's carry rule: the approval is at the head or in `carriedFrom`, whether or not `resolvedFrom` records a conflict resolution.
  `Ready` reads that proof and the per-check results in review mode (`ApprovalCheck{}`), as `ready_test.go` does.
  The sequence path supplies raw approval history through the harness and complete forward-merge answers through the worker client, so the evaluator derives the proofs.
  Checks read only at an older head remain unread at the current head in both the code and the model.
  Malformed records still fail their traces.
  The verdict sample keeps 64 traces of 30 steps, its event census and all coverage minimums.
  The sequence sample keeps sixteen traces of twenty steps and its existing listed actions, not the full model step: `approve`, `dismiss`, `checks`, `rank`, `enter`, `remove`, `evaluate`, `reconcile` and `idle` (`testdata/sequence_actions.qnt`).
  It has no base-conflict transition, so it drives no base conflict, and its comparison of Dispatch's records reads no `Conflicting`.
  It drives neither `configureCap` nor `readGap`, and still rejects a cap, read age or repository never read (`readAndUncapped`).
  All readers use the same strict pull decoder for current, recorded, posted and rank-control facts.
  On 2026-12-08, all eight readiness-mapping cases in `TestModelDecoderBoundaries` passed.
  Before removing the readiness refusals, its running-check and resolving-merge cases both failed on those refusals.
  The cases check per-check lists, clean and blocked approval proofs, and the real `Ready` verdict.
  `TestModelDecoderBoundaries` also refuses a missing or malformed `windowRequired` and checks both optional and required configured-cap projections.
  `accepted-race.itf.json` has only a schema migration: `windowRequired: true` on each facts copy, `capStarted: false` on each state, and a zero `window-required` count.
  Its two lost-enqueue transitions, picks, queue membership and verdict trajectory are unchanged; this migration is not a new proof run.
  `accepted-race-original.itf.json` remains untouched.
  On that date, the sequence replay exited 0 after 369 states and 345 steps.
  It compared 1,320 verdicts: 1,108 agreements, 212 known rank failures and no unexpected difference.
  The known failures were 2 cross-project ties, 23 priority-before-board cases, 187 equal-board-place cases and no `blocked_by` case.
  It recorded no entry continuation after a known production refusal.
  It still logged `full conformance: FAIL` for the old rank.
  The verdict replay on that date exited 0 after 2,073 states and 7,536 head verdicts; later archived counts are in "Results measured at `ded1fd31`", not counts for the current model.
  It made 15,121 comparisons: 13,236 agreements, 1,885 known rank failures and no unexpected difference.
  The known failures were 70 cross-project ties, 39 priority-before-board cases, 1,756 equal-board-place cases and 20 `blocked_by` cases.
  The admission list compared 7,536 heads: 6,612 agreements, 924 known rank failures and no unexpected difference.
  Those admission failures were 26 cross-project ties, 10 priority-before-board cases, 887 equal-board-place cases and 1 `blocked_by` case.
  No state was refused for readiness, and the readiness-refusal counters and report are removed.
  The replay still logged `full conformance: FAIL` for the old rank.
- **Approval records in the sequence replay.** `windowDriver.approve` gives each approval a fresh reviewer, including one at an already-approved commit. The model keeps a set of approved commits; `comparePull` compares the real records as that set. Distinct reviewers keep the earlier review record visible on fake GitHub if a repeated approval event is lost, so a later `DismissAll` dismisses every review, including the record Dispatch still holds. Replacing that reviewer's record with a new review ID would leave the old approval in Dispatch after dismissal of the unseen new ID.
- **Standing review dismissals.** `DismissAll` marks each undismissed standing review dismissed in the fake GitHub, then delivers one dismissal event per selected review.
  `TestWindowCarryAgreesWithTheModel/dismissalClearsCarry` compares a carried approval before dismissal, the member's absence after its approval is dismissed, and readiness from a new approval at the current head with nothing carried.
  `carryDriver.comparePull` compares raw standing reviewer identities and commits as well as the model's approval set; this claims no approval-history or first-approved-boundary comparison.
- **Observed run identity.** `windowDriver.posted` applies a later output patch only to the same latest run ID at that head. `TestSequenceObservationIgnoresAnOlderRunsPatch` writes two runs through the fake GitHub, patches the newer run, then patches the older run. The captured observation must keep the newer run's title and failing conclusion, and the queue-entry consumer must still refuse entry.
- **Queued conclusion control.** `queuedSharedConclusionPropertyControlTest` applies the test-local `queuedStayConclusion` predicate to the sound post before corruption. It rejects that predicate on the same post after changing only `passes` to false. The queued alias, conflict-holder diagnostics and action bound are unchanged.
- **Directed coverage of the agreement minimums.**
  `modelReplayCount.require` needs an agreeing verdict of each kind, a named holder, a queued holder, and each unread category, plus comparisons on capped, past-gap and never-read facts, and on facts where an open pull request outside the queue, and one in the queue, conflicts with the base.
  The categories are `checks`, `conflict`, `issue`, `reviews`, `stack` and `state`.
  The scripted sibling modules routed by `modelScenarioFiles` (`modelScenarios`) and the saved race meet these minimums without the sample.
  Each scripted run's reach check names the state it must compare.
  `reviewsReadRefused` takes the model's `failedRead(2, "reviews", 1)`, then `evaluate`, from the model's start.
  `readiness` returns `reviews`, and `ownUnread` includes it in head 2's Not judged verdict, as R8 requires.
  Its reach check requires that verdict to name only #2's own reviews.
  Request #4, which conflicts with #2, is Not judged on #2's state.
  The run computes `rankControl` with `rankControlAt` and `rankControlOf`, and uses `replayModelVerdicts` and the existing counters.
  It supplies no hand-written code verdict.
  `readGapRecovery` ages a complete repository read to the boundary, then past it with a cap configured, and renews it by reconcile.
  Its reach checks require #4 held at the boundary, giving way past it, and held again after the complete read under the cap.
  `neverReadRecovery` requires head 2 Not judged before and at the never-read boundary, giving way past it, and free after its first complete read.
  `capLayerWait` uses `capStackTest`'s unapproved lower layer: #2 waits for layer #1 under a cap of 1, and #3 takes the place.
  `baseConflictHolderCleared` replays `baseConflictUnqueuedTest` and `baseConflictClearedTest`: ready #2's head conflicts with the base, so #2 holds nothing and #4 and #2 are free. Then #3's required check fails, which changes no hold, so the later posts differ from the start's. The conflict clears, and #2 holds #4 again.
  `baseConflictQueuedHolder` replays `baseConflictQueuedTest`: #2 enters the queue, then its head conflicts with the base. Head 2 stays queued and passing, and the queued #2 holds #4 and #3, which it does not rank above (R25): the run's start is the model's but for #3's issue key, `A`, created before #2's `ACME-2`, so #3 ranks above #2 at their one board place.
  `baseConflictLostObservation` replays `baseConflictLostObservationTest`, with #3's delivered check failed rather than passed, for the same reason: #4 stays held on records that lack the lost conflict, and is free once the reconcile reads it.
  `baseConflictSettlesReadiness` starts from a state the model reaches: #2 stands approved at its head 6, unqueued, with its required check running there, its approval at head 2 behind a conflict-resolving merge, and head 6 in conflict with the base.
  The replay decodes those checks and resolution facts without a readiness refusal.
  The base conflict settles readiness first, and #2 and #4, whose change conflicts with head 6, are compared free.
  `pushedHeadChecksUnread` replays `pushedHeadUnreadChecksNotJudgedTest`. #3, closed, is at head 6, so #2's forward push there keeps head 6's answers, among them that #4's change conflicts with head 6, and carries #2's approval at head 2. Before any checks event or reconcile, Dispatch holds only head 2's checks: head 6 is Not judged on #2's own checks, and #4, which #2 ranks above, on #2's state. The reconcile reads the running check at head 6, a passing check follows, and #2 is ready and holds #4. Its reach checks name all three verdicts.
  Each of these compares the code's verdict through `Needed` and `Evaluate`, and the existing counters count it.
  The existing agreement counters must include actual `gives-way` and `waits-for-layer` comparisons; reaching or decoding these records alone is not enough.
  Known rank failures satisfy no agreement minimum.
  A PASS of the scripted runs and saved race proves this directed coverage, not a pass of the sample.
  A sampled trace that reaches an approval behind a conflict-resolving merge, a running or missing required check, a base conflict or checks read only at an older head is compared like any other state.

## Archived runner inventory at the first parent

This section through “Definition controls” preserves the first parent's runner inventory, original-row mapping, proof rationale and measurements.
Its old CLI words and manifest fields are archived evidence, not current execution instructions.
The executable replacement for every effective row is [native-checks.md](native-checks.md).

The archived manifest entry `merge-window` at `7a5900ba2aaa9948614aa5a87c5716f77db4e2f0` had these parts:

- **Properties.** 180 Quint properties and 7 Go properties.
  - The 21 non-temporal properties (12 holds, 2 violates and 7 witnesses) name `depths: ["deep"]` and no stage: at `deep` the simulator checks each on `merge_window_full`, and TLC checks the violates and witnesses on `merge_window_deep`, at that depth's bounds. The 12 holds' `exhaustive` rows come from their induction proofs on `merge_window_deep` instead ("Results from induction and from TLC").
  - Their 21 `<p>AtCi` aliases in `merge_window_checks` name `stage: simulate` and `depths: ["ci"]`: the fast check's simulator decides each on the fifteen fixtures, and so its planted faults. TLC never runs them, so no exhaustive baseline can leave a simulated fault without a result.
  - The 9 temporal ones name `stage: exhaustive` and a selector on a module of `merge_window_fast.qnt`, so every depth checks them on one small instance ("The fast check at `ci`"). The `deep` depth checks the same bodies on the full environment, on the fixtures and on the scenarios through the aliases below.
  - 129 properties run at `deep` alone with their own selectors ("Every original check and where it runs"). Each names `depths: ["deep"]`.
- **Faults.** 86 planted fault registrations ("Planted faults"):
  - the 13 original faults and the three of the queue cap and the read gap (`no-cap`, `cap-lowest-first`, `early-give-way`), each on the property it names. The 12 of a non-temporal property run at `deep` on the original property, simulated on `merge_window_full` and by TLC on `merge_window_deep`, with the observation matrix `24137c8d` gave three of them (`unread-as-none`, `ignore-conflicts`, `no-queue-hold`), in which `ignore-conflicts` now permits a co-violation of `entryRespectsCurrent` ("Planted faults"), and one permitted co-violation of `entryRespectsCurrent` for each of the three new ones; `approval-only` and `window-dequeues` run at `ci` on `holdersReadyAtCi` and `windowNeverDequeuesAtCi`, as they did there. The four of a temporal property run at both depths on the fast instances;
  - 10, `<fault>-at-ci`, that plant the patch of each other fault of a non-temporal property on its `<p>AtCi` alias, so the fast check runs every fault of a model property;
  - 3, `<fault>-at-deep`, that plant `shared-head-per-member` (with its matrix), `no-inheritance` and `same-stack-alias-deadlock` on `topReachesQueueDeep` at the depth's 300-second fault bound, the run `24137c8d` gave each on the full environment;
  - 18 that plant the same patches on the selector properties of the original rows (15) and of the cap-and-gap fixtures (3), at `deep`;
  - 7, `<fault>-on-fixtures`, that plant the patch of each original fault with an observation matrix on the fixtures at `deep`, and carry that matrix ("Fault co-violations: the complete historical observation matrix").
  - 11 that planted `code-*.patch` changes of production code: `verdictAgreesWithTheModel` and `windowSequenceAgreesWithTheModel` (five), `stackJoinAgreesWithTheModel` (one), `windowCapTailAndNeverReadAgreeWithTheModel` (four) and `windowCarryAgreesWithTheModel` (one), each at both depths. The current native schedule requires thirteen code faults, including two carry faults and the additional creation/key-order fault, each after its part's complete baseline. Their rows and exact disagreement selectors are in `native-checks.md`.
  - 15 for the five faults added for the holds that had none (`reconcile-dequeues`, `lower-rank-holds`, `entry-collapses-race`, `entry-never-queues`, `never-release-holder`), three each: the first three at `ci` on the `<p>AtCi` aliases and the two temporal ones on `merge_window_fast_holder` at both depths; `<fault>-on-fixtures` at `deep` with 1,800 seconds, `lower-rank-holds` and `never-release-holder` carrying observations; and `<fault>-deep` on the full environment.
  - 6 readiness-fault registrations. The current schedule retains the three `base-conflict-ready` registrations: `holdersReadyAtCi` at `ci`, `holdersReadyDeep` at `deep` with its 300-second fault bound, and `holdersReadyOnFixtures` at `deep` with 1,800 seconds and its complete observation universe. The three resolution-barrier registrations are not current obligations.
  A fault registered more than once with one patch, on a base property and on an alias, is the same semantic fault checked at more than one scope; "Planted faults" lists each registration and its scope, and none stands in for another.

- **Code.**
  `code` is `packages/envoy/internal/dispatch/mergewindow`.
  `code-reconcile-returns-before-read` patches `packages/envoy/internal/dispatch/delivery/window_reconcile.go`, outside `code`: the sequence replay's Go tree holds it as a package dependency, and the command's `reads` names it as a fault patch target, which the data of `//.github/ci/jobs:formal-models_steps` held at that commit, exported by `packages/envoy/internal/dispatch/delivery/BUILD.bazel`.
  That target is gone: at this revision the data lists of `//.github/ci/jobs:model-merge-window_steps` and `//.github/ci/jobs:formal-models-deep_steps` hold the file ("Run the model").

- **`ci` depth, the fast check.** It alone holds a merge. CI runs it with `--enforce-limit`, one job per leg, and each leg must end within the 5-minute `limit` ("The fast check at `ci`").
  - Four legs: `simulate` runs `typecheck` and `simulate`, and so every fault the simulator catches; `exhaustive` runs `typecheck` and `exhaustive`, and so every TLC check and the faults of the temporal properties; `tests` runs `typecheck` and `test`; `go` runs only `go-tests`, including the eleven code faults.
  - `simulate` samples `merge_window_checks`, the fifteen fixtures: seed 6540, 2,000 samples of 15 steps.
  - `exhaustive` runs TLC only on the temporal instances of `merge_window_fast.qnt`, with 1 worker and a 3 GiB heap, so a 4-core runner runs four checks at once. Each run and transpile has 240 seconds. The stage's own entry (`merge_window_fast_holder`) checks no property without a selector, since every property without one is `deep` alone.
  - The `test` stage runs `merge_window_test.qnt`, `merge_window_fast_test.qnt`, the guard of the fast instances' literal starts ("Literal starts"), and `merge_window_deep_test.qnt`, the regressions of the inductive invariants ("Induction predicate and finite carriers"), at the depth's 2,000 samples.
- **`deep` depth, the scheduled run on `main`.** It checks every row of "Every original check and where it runs" with the bound, fairness and selectors that row was registered with.
  - `simulate` samples `merge_window_full` with 50,000 samples of 30 steps and a new seed for each run. Each simulation has 6,300 seconds: twice the 3,135 s that 50,000 samples take at the rate measured in a development pod on 2026-12-06 (2,000 samples of 30 steps of the twelve holds in 132 s, 16 samples a second), since the runner's default of 600 s is below the need. The three new holds add to each sample's cost, which no run has measured at 50,000 samples.
  - `exhaustive` runs TLC on `merge_window_deep`, the full environment, with 8 workers and a 16 GiB heap: its temporal properties, violates and witnesses, and every planted fault on it. It runs Apalache for the Apalache rows, among them the induction proofs that give the unpatched rows of the full environment's 24 holds, which no TLC run checks ("Results from induction and from TLC"). The rows with selectors run on their own entries, and each Apalache row names the heap of its archived run ("Per-row bounds").
  - Each hold group that TLC runs has 17,200 seconds, the bound the census rows were registered with: twice the longest archived single-fixture safety run (8,600 seconds). Each transpile has 1,800 seconds, the default those rows had. The original properties' other runs keep the depth's earlier bounds: 600 seconds for each temporal run, 60 for each violate, 240 for each witness and 300 for each fault. Every census row that had a kind's bound before names it as its own `timeout` ("Per-row bounds").
  - The runner runs the stage one build Job per row, by the manifest's selectors. The original properties' holds and their `<p>Deep` aliases form the row `holds:merge_window_deep.qnt:merge_window_deep`, which runs their 20 induction proofs and their faults and no TLC hold run; their 2 violates and 7 witnesses make rows of their own on that entry. The cap-and-gap fixtures' hold group, `someGaveWay`, `someGaveWayDeep`, `someGaveWayOnCapGap` and `holdersInvariantStepRemoveTail` remain rows of their own; `inductiveInvariantStepRemoveTail`, like every other induction proof that a hold names, runs in that row.
  - The queue cap's setting, the read gaps and the tail removal are in the full environment's step, so every row on `merge_window_deep`'s step, on `stepWithin(K)` and on `race_bounds`' steps explores a larger state space than its archived run did, and the fixtures' rows from `init` take the four new fixtures too; the stack rows (`stackInit`) and the scenarios' rows explore what they did. Each Apalache row's start chooses the new fields of the facts and of a verdict. No registered bound was raised or lowered for that growth; the archived timings measure the smaller spaces.
  - Version 41 removes R19's former rank setting from every start and facts copy. `merge_window_deep`, `race_bounds`, `merge_window_full`, the fixtures, fast instances, temporal scenarios and both Apalache starts now use board rank alone with the `blocked_by` rule. Each Apalache facts copy chooses `blocks`, `finished` and the four check results. The full environment adds one `blocking` event and lets a checks event report any of those four results. All selectors, state/action bounds, sample counts, seeds, timeouts, heaps, worker counts and fairness assumptions remain registered as before. No TLC or Apalache row was run for this change.
  - The readiness clauses add two base-conflict changes to the full environment and a `resolved` choice to forward pushes, without removing any old choice. Both Apalache starts choose the new pull fields for every facts copy. Fixture `init` includes both new readiness starts; stack and cap-gap starts remain unchanged. Every remaining deep selector, backend, heap, worker count, duration, state/action bound and fairness assumption stays as registered. Before/after deep measurements and CI timing are reported separately by their checker invocation; none was run for this change in the development pod.

Six rows pass the 86,400 s a build Job may run and continue from TLC's checkpoint in later Jobs: `staleBecomesCurrentDeep`, whose every check is a TLC run, and five that also run simulations, each of which fits one Job (6,300 s): `holds:merge_window_deep.qnt:merge_window_deep` and `topReachesQueueDeep`, with the observation matrices of the faults planted on them, and `holds:merge_window_checks.qnt:merge_window_checks`, `staleBecomesCurrentOnFixtures` and `topReachesQueueOnFixtures`, with the `<fault>-on-fixtures` matrices.
`holds:merge_window_deep.qnt:merge_window_deep` also runs the 20 induction proofs of its holds, each Apalache check whole in one Job, so its Job takes their 200 GiB heap ("Results from induction and from TLC").
The bounds stay as registered; no bound and no observation is cut to fit a Job ("Bounds below the archived need, for the runner coordination").

## The fast check at `ci`

The `ci` depth is the check that holds a merge (the plan's decision of 2026-12-05, part 1).
CI runs each native part as a leg of the `model-merge-window` job, on GitHub's `ubuntu-24.04-arm` runner (4 vCPU, 16 GB), and each leg must end within the job's 5-minute `timeout-minutes`.
It runs every retained model fault and the added `cap-while-optional` fault, plus all thirteen code faults, every witness and every Go conformance test, the types and the `quint test` cases.
It is no proof: every original row runs at `deep` with its registered bound ("Every original check and where it runs").
The native steps split these checks into 44 parts: the original 43 plus the cap-applicability baseline/control leg, with its own full passing baseline and unchanged five-minute deadline ([native-checks.md](native-checks.md)).
The archived runner grouped the same checks into four legs:

| Leg | Stages | Checks |
| --- | --- | --- |
| `simulate` | `typecheck`, `simulate` | The 21 `<p>AtCi` aliases (12 holds, 2 violates, 7 witnesses) on the fifteen fixtures by the simulator alone, and the 17 faults of model properties that the simulator catches |
| `exhaustive` | `typecheck`, `exhaustive` | The 9 temporal properties on their instances by TLC, and the 6 faults of temporal properties |
| `tests` | `typecheck`, `test` | The `quint test` cases of `merge_window_test.qnt`, of `merge_window_fast_test.qnt`, the guard of the four literal starts ("Literal starts"), and of `merge_window_deep_test.qnt`, the regressions of the inductive invariants, at 2,000 samples, seed 6540 |
| `go` | `go-tests` | The seven Go replays, four requiring PostgreSQL, then eleven code faults, each its replay run again on a patched tree after a passing baseline; the native schedule adds the second carry fault and the creation/key-order fault, for thirteen |

The archived runner's other three legs typechecked the same model entries, so its Go-only leg did not repeat that work.

**What the earlier proposal measured, and what changed.** A run of the earlier `ci` design on 2026-12-06 (4 CPUs, 16 GiB, amd64) took 667.0 s without `--enforce-limit` and stopped at the limit with it. Its exhaustive stage ran the 12 holds again in one TLC run on a three-scenario `init` of the fast module, whose module was not the simulator's; that run reached its 240 s bound (2,885 states), so each of the 12 non-temporal faults the simulator had caught also got an exhaustive row with no result (`unpatched property did not pass`), and TLC checked the 8 witnesses and 2 violates again. The temporal instances took 121.6 to 191.4 s for 2,018 states (`failedHolderInit`), and `topInit` reached its bound at 1,002 states. Each of their states pays for every head's verdict and for the enabledness of each fair action, among them `enter`, whose next state judges every head again, and the instances took the queue's free choices: a merge group's result, a landing's conflict answers from `CATALOG`, a lost event on each queue move, on four requests and eight heads. This design:

- checks every non-temporal property at `ci` through a `<p>AtCi` alias that names `stage: simulate`, so the simulator alone decides it and its faults, and TLC runs none of them on a stage entry; the original properties keep their `deep` checks, by both stages, as `24137c8d` registered them;
- runs each temporal property and its faults on a module instantiated with only the requests and heads its scenarios need, with every merger's entry delivered and a queue that lands its first entry with one of the worker's answers (none), under weak fairness of the evaluator, the reconcile, each request's entry and that queue step. The properties' bodies are `merge_window`'s; the fairness conditions are the full model's in kind, written over the module's own entry and queue steps, as `merge_window_deep` writes its own over `queueResult`.

A temporal property cannot be simulated, since Quint's simulator checks invariants and no native simulate step names a temporal property, so each temporal property and its faults run on one of these instances, at both depths:

| Instance | Scenarios and environment event | Properties on it | Faults on it |
| --- | --- | --- | --- |
| `merge_window_fast_holder` (requests 2 and 4, heads 2 and 4) | `failed-holder`: 2 is ready and holds 4, whose required check failed; the environment fails 2's required check while its approval stays, delivered or lost | `staleBecomesCurrent`, `holderEventuallyReleased`, `readyReachesQueue`, and the controls `staleWithoutEvaluator`, `staleWithoutReconcile`, `holderWithoutEvaluator`, `readyWithoutMerger`, `topWithoutMerger`, which must be violated | `own-push-only`: with no own push the evaluator never posts again, so the stale posts stay |
| `merge_window_fast_top` (requests 2 to 4, heads 2 to 4) | `shared-head` (`sharedHeadTopEntersTest`), `stack-rank` (`stackRunRankTest`, the lower layer numbered 4), `shared-layer` (`sharedHeadLayerOldRuleDeadlocksTest`), chosen at init; no environment event | `topReachesQueue`, which must hold on each | `shared-head-per-member`, `no-inheritance`, `same-stack-alias-deadlock`: each deadlocks its scenario with the top ready request out of the queue, as the named test shows |

| Fault | Named property | Form at `ci` | Archived time or v41 local result |
| --- | --- | --- | --- |
| `own-push-only` | `staleBecomesCurrent` | TLC on `merge_window_fast_holder` | 49.2 s, 47.3 s of it the transpile |
| `approval-only` | `holdersReadyAtCi` | simulator, fixtures | 16.1 s |
| `window-dequeues` | `windowNeverDequeuesAtCi` | simulator, fixtures | 13.8 s |
| `unread-as-none-at-ci` | `entryRespectsCurrentAtCi` | simulator, fixtures | 14.4 s |
| `ignore-conflicts-at-ci` | `holdersConflictAtCi` | simulator, fixtures | 15.8 s |
| `no-queue-hold-at-ci` | `queuedConflictNeverFreeAtCi` | simulator, fixtures | 13.4 s |
| `shared-head-per-member` | `topReachesQueue` | TLC on `merge_window_fast_top` (`shared-head`) | 67.2 s |
| `top-layer-only-at-ci` | `entryRespectsCurrentAtCi` | simulator, fixtures | 13.8 s |
| `no-stacks-at-ci` | `stackNeverHoldsItselfAtCi` | simulator, fixtures | 16.8 s |
| `per-layer-rank-at-ci` | `holdersHigherAtCi` | simulator, fixtures | 16.3 s |
| `no-inheritance` | `topReachesQueue` | TLC on `merge_window_fast_top` (`stack-rank`) | 61.3 s |
| `same-stack-alias-at-ci` | `stackNeverHoldsItselfAtCi` | simulator, fixtures | 16.9 s |
| `same-stack-alias-deadlock` | `topReachesQueue` | TLC on `merge_window_fast_top` (`shared-layer`) | 65.2 s |
| `no-cap-at-ci` | `capRespectedAtCi` | simulator, fixtures (`cap-full`) | 21.6 s |
| `cap-lowest-first-at-ci` | `capByRankAtCi` | simulator, fixtures (`cap-rank`) | 21.4 s |
| `early-give-way-at-ci` | `giveWayOnlyPastReadGapAtCi` | simulator, fixtures (`give-way`) | 16.5 s |
| `base-conflict-ready` | `holdersReadyAtCi` | simulator, fixtures (`base-conflict`) | not measured here |
| `reconcile-dequeues` | `windowNeverDequeuesAtCi` | simulator, fixtures | 2026-12-08, locked 2-CPU pod: caught in 10.739 s |
| `lower-rank-holds-at-ci` | `highestNeverHeldAtCi` | simulator, fixtures | 2026-12-08, locked 2-CPU pod: caught in 12.575 s |
| `entry-collapses-race-at-ci` | `noRaceInOneTransitionAtCi` | simulator, fixtures | 2026-12-08, locked 2-CPU pod: caught in 11.968 s |
| `entry-never-queues` | `readyReachesQueue` | TLC on `merge_window_fast_holder`, weak fairness unchanged | 2026-12-08, locked 2-CPU pod: caught at 26 distinct states; 43.322 s transpile plus 3.569 s TLC, 46.891 s in all |
| `never-release-holder` | `holderEventuallyReleased` | TLC on `merge_window_fast_holder`, weak fairness unchanged | 2026-12-08, locked 2-CPU pod: caught at 53 distinct states; 40.445 s transpile plus 2.856 s TLC, 43.301 s in all |
| `code-board-order-reversed` | `verdictAgreesWithTheModel` | `go-tests`: `TestVerdictAgreesWithTheModel`; `boardOrderInProject` | v41 local Go run: exit 1 on an unexpected Free verdict where both model and rank control hold #4 by #2; patch reversed |
| `code-approval-alone` | `verdictAgreesWithTheModel` | the same registered replay | 2026-12-08, isolated patched copy: apply check exit 0; replay exit 1 with 252 unexpected verdict differences and 83 admission-list differences, no readiness refusals; unpatched replay exit 0 |
| `code-base-conflict-ready` | `verdictAgreesWithTheModel` | the same registered replay; `baseConflictHolderCleared` | 2026-12-08, isolated patched copy: apply check exit 0; replay exit 1 with 8 unexpected verdict differences and 4 admission-list differences, no readiness refusals; `baseConflictHolderCleared` fails at state 2 because the code holds #4 by #2 while the model and rank control free it; unpatched replay exit 0 |
| `code-reconcile-returns-before-read` | `windowSequenceAgreesWithTheModel` | `go-tests`: `TestWindowSequenceAgreesWithTheModel` | recut for `Pass`'s `r.clock` form, committed as `2a7dfcc3`; 2026-12-08, an isolated patched copy of `1e2e9fca` with the recut patch: apply check exit 0; the sequence replay exit 1 with `Dispatch's records` differing from the model's after `reconcile` (states 3, 4 and 7 of its traces); the unpatched replay passes the same test |
| `code-window-dequeues` | `windowSequenceAgreesWithTheModel` | the same registered replay | 2026-12-08, an isolated patched copy of `ded1fd31` with the patch's mutation corrected to GitHub's input (`dequeuePullRequest(input: {id: $id})`; the earlier form named a `number` argument that GitHub does not take, and the serial Go leg caught that form too): apply check exit 0; replay exit 1 with `the window took [2] out of GitHub's merge queue with a dequeue call; no step of the window removes a queued pull request` at state 3 and at eleven further states; the unpatched replay passes |
| `code-stack-join-skipped` | `stackJoinAgreesWithTheModel` | `go-tests`: `TestStackJoinAgreesWithTheModel`; `sharedHeadStackJoin` | 2026-12-08 on `0dbef3a6` with the replay added (committed as `92488f12`), isolated patched copy: apply check exit 0; the narrow replay exit 1 at state 0 with the code holding #3 and #4 by #2 where the model and rank control free both, and an admission-list difference; the unpatched narrow replay exit 0 with 4 states, 20 verdict comparisons agreeing and 8 admission comparisons agreeing, no known rank failure and no other difference |
| `code-tail-removes-building` | `windowCapTailAndNeverReadAgreeWithTheModel` | `go-tests`: `TestWindowCapTailAndNeverReadAgreeWithTheModel` | 2026-12-08 on `92488f12` with the replay's files added (committed as `e956dc23`), isolated patched copy: apply check exit 0; replay exit 1 at scripted state 9 (`removeTail`): GitHub queue `[]` against the model's `[1]`, and dequeue mutations `[3 2 1]` against the model's `[3 2]`; the unpatched replay exit 0 |
| `code-tail-ignores-cap` | `windowCapTailAndNeverReadAgreeWithTheModel` | the same registered replay | 2026-12-08 on `92488f12` with the replay's files added (committed as `e956dc23`), isolated patched copy: apply check exit 0; replay exit 1 at scripted state 2 (`enter`): the real tail plan lists an entry where the model has no cap; the unpatched replay exit 0 |
| `code-cap-not-applied` | `windowCapTailAndNeverReadAgreeWithTheModel` | the same registered replay | 2026-12-08 on `92488f12` with the replay's files added (committed as `e956dc23`), isolated patched copy: apply check exit 0; replay exit 1 at scripted state 8 (`evaluate`): the real evaluator posts a passing free check where the model posts `waits-for-cap`; the unpatched replay exit 0 |
| `code-never-read-no-give-way` | `windowCapTailAndNeverReadAgreeWithTheModel` | the same registered replay | 2026-12-08 on `92488f12` with the replay's files added (committed as `e956dc23`), isolated patched copy: apply check exit 0; replay exit 1 at scripted state 4 (`evaluate`): the real evaluator keeps a failing Not judged check where the model gives way with a passing one; the unpatched replay exit 0 |
| `code-withhold-resolving-base-carry`, `code-carry-across-own-commit` | `windowCarryAgreesWithTheModel` | `go-tests`: full `TestWindowCarryAgreesWithTheModel`, fast and deep | No result claimed for these replacement faults |

The simulator times are archived, from `run merge-window --depth ci --stage simulate --jobs 2` on 2026-12-06 in a development pod (2 CPUs), before the later changes of root spec v41 and the faults added since, each the whole check, about 10 s of which is Quint's start: the 15 holds gave no violation in 77.4 s, every witness was observed in 29.6 s, `noRaceAtCi` and `noRaceInTwoTransitionsAtCi` were violated in 12.2 s and 13.1 s, and each fault above was caught; the simulate stage took 77.6 s and the faults 130.5 s, 208.1 s in all at 2 slots ("Results measured at `ded1fd31`" records later archived legs).
The `tests` leg took 151 s in the same pod on 2026-12-06 after the literal starts (`run merge-window --depth ci --stage typecheck --stage test --jobs 2`): the types 13.2 s and 16.8 s, then `merge_window_test.qnt` in 130.2 s beside `merge_window_fast_test.qnt` in 22.4 s, every case passing.
The `exhaustive` leg passed twice at `bef502d6` in a build Job (amd64, 4 CPUs, 16 GiB, `--jobs 4`): 171.0 s without `--enforce-limit`, then 161.4 s with it.
Each run decided every row of the leg, the nine temporal properties and the four temporal faults that the manifest then registered at `ci` (`own-push-only`, `shared-head-per-member`, `no-inheritance` and `same-stack-alias-deadlock`), with no FAIL, NORESULT or NOTRUN.
The table's TLC times come from the enforced run, with the literal starts below.
These are build-cluster measurements, not measurements of the arm64 CI runner.

The `go` leg at `da4a2663` did not pass in the same build class.
Its cold run took 541.2 s, including about 270 s of Go build time.
The warm run with `--enforce-limit` took 232.6 s but still failed.
The verdict replay refused cap and read-gap states whose producers were not on its base.
The sequence replay disagreed at state 5 of sampled trace 13.
Both code-fault baselines failed, so none of the four code faults ran.
These runs do not measure a passing Go leg or establish its compliance with the five-minute limit.
The TLC times are those of one run of the earlier single `search` leg (`simulate` and `exhaustive` together) at `e55be2e7`, in build Job `model-mw-fast-5whgx` on 2026-12-06 (amd64, a 4-CPU and 16 GiB limit, `--jobs 4`). Without `--enforce-limit` every check passed in 323.8 s, over the 5-minute limit; with it, the five temporal faults gave no result at the limit. TLC itself took 4 to 12 s per check (15 to 469 states). The time is in the eight transpiles, 72 to 87 s each: the three unpatched instances and one patched tree for each temporal fault. One `quint compile --target json` of `merge_window_fast_holder` alone took 33 s and wrote 115 MB. The stages' wall times there were: types 20.7 s, `simulate` 93.0 s, `exhaustive` 190.1 s, and the faults 216.6 s, side by side on the four slots. So the fast check splits that leg in two, `simulate` and `exhaustive`, each a job of its own on its own runner; no check moves out of `ci` and no bound changes. The two legs' times on the CI runner are owed.

### Literal starts

Each fast instance's `init` assigns its start as a literal of `merge_window_fast_starts.qnt`: `failedHolderStart` for `merge_window_fast_holder`, and one of `sharedHeadStart`, `stackRankStart` and `sharedLayerStart` for `merge_window_fast_top`.
Each literal is the value of `W::startState(<facts>, List())` for the facts of its scenario in `merge_window_fast.qnt`, so TLC starts every check, and every fault's check, from the same state as before, and no check, bound or fairness changes.

**Why.** The `exhaustive` leg's time was in its transpiles, and most of a transpile was Quint's own conversion of `init`.
Node's CPU profile of Quint 0.35.0's `compile --target tlaplus` of `merge_window_fast_holder`, in build Job `model-mw-quintprof-l825h` on 2026-12-06 (amd64, a 4-CPU limit), gave `convertInit` 64.8 s of the 122.6 s it covers, 46.2 s of that in `InitDefsFinder.enterDef` and `exitDef`.
`InitDefsFinder` (`quint/src/ir/initToPredicate.ts`) walks a definition again for each path from `init` that reaches it, keeps each name it meets in an array with its duplicates, and tests every definition against that array; an `init` that calls `startState` reaches the whole evaluator through `postAll`.
Quint's public `main` at `18a7095560` has the same `InitDefsFinder` file.
Quint's part of a transpile, measured as `quint compile --target tlaplus --server-endpoint=localhost:1`, which exits once Quint's own work has ended, in a development pod (2 CPUs) on 2026-12-06: with the literal starts `merge_window_fast_holder` took 26 s and `merge_window_fast_top` 27 s.

**The guard.** `merge_window_fast_test.qnt` asserts that each literal equals the start it stands for, one case for each, and the `tests` leg runs it at every depth.
A change that leaves a literal stale fails it: on 2026-12-06, a copy whose `failedHolderFacts` named a second failed check, with the literals not written again, failed `failedHolderStartTest` alone (`quint test`, seed 6540; exit status 1).

**When to write them again.** `generate_fast_starts.py` is the only way the literals change; the file says so at its top and is never edited by hand.
Run it whenever `merge_window_fast_test.qnt` fails: after a change of `merge_window.qnt`'s `State`, `Facts` or verdict records, of anything `startState` computes (the evaluator that `postAll` reaches among it), or of a fast scenario's facts.
It runs the pinned Quint that `$QUINT` names, with `QUINT_HOME` exported, as `.github/actions/install-model-tools/install.sh` prints them ([Run a model](../README.md#run-a-model)); from the repository root, once they are exported:

```sh
python3 tests/models/merge-window/generate_fast_starts.py
```

It computes each start with `quint run --max-steps=0` on a scratch copy and writes the literals sorted, so a second run on the same model writes the same bytes; on 2026-12-06 it took 29 s in a development pod and wrote this revision's file byte for byte.
A planted fault never changes a start ("Planted faults"): a fault that needs another start patches its own literal, and no `init` computes its start again.

## Every original check and where it runs

The recovered model ran 72 check rows through private shell runners, 19 of them with a planted fault (`runs/checks/*.txt` at source commit `4ed2b8c74e5`, which this directory no longer carries).
The manifest entry registers the 63 remaining rows at the `deep` depth, the scheduled run off the merge path, with the bound and fairness of each registration; [native-checks.md](native-checks.md) gives each row's native steps, bound and resources.
A property's `quint` object names the main file, module, init, step, backend and Apalache step bound of its original row ([the archived entry's parts](#archived-runner-inventory-at-the-first-parent)), and its `stage` is `exhaustive`, the one stage that takes these selectors.
Each selector property names `depths: ["deep"]`. The fast check at `ci` runs none of them; it checks the original properties on its own instances, the non-temporal ones through their `<p>AtCi` aliases ("The fast check at `ci`").
Property names are unique across the model, so a predicate that runs again under another selector runs as a model-local alias: a definition equal to the one it names, declared in the module its row runs in.
No alias changes a predicate.
A fault row with a selector is a fault on the alias that carries that selector, and that alias, unpatched, is the fault's baseline.

| Entry | Main file and module | Original check files |
| --- | --- | --- |
| checks | `merge_window_checks.qnt`, `merge_window_checks` | `ci-states.txt`; `stack-native.txt` from `stackInit` |
| deep | `merge_window_deep.qnt`, `merge_window_deep` | `faults.txt`, the six `h-*.txt`, `holds.txt`, the seven `ind-*.txt`, `k1.txt`, `k2.txt`, `rest.txt`, `shared-k3.txt`, `shared-k4.txt`, and the four single-property files |
| race | `race_bounds.qnt`, `race_bounds` | `race.txt` |
| scenarios | `temporal_scenarios.qnt`, `temporal_scenarios` | `scenarios.txt` |

In the table below, S6 is `entryRespectsCurrent holdersReady holdersHigher holdersConflict highestNeverHeld windowNeverDequeues`.
N2 is `stackNeverHoldsItself queuedConflictNeverFree`, the two safety properties added since the rows were written.
T4 is `staleBecomesCurrent,holderEventuallyReleased,readyReachesQueue,topReachesQueue`, and T3 is T4 without `topReachesQueue`.
`<p>Deep` names, for each property p of the row's list, the alias of p with that suffix, and likewise `<p>OnFixtures`, `<p>OnStacks` and the other suffixes.
A selector is the entry, the init, the step and the backend, with the step bound of an Apalache row; `init` and `step` are each module's own.
"Hold group" is the `deep` depth's `hold` bound, 17,200 seconds, which the holds of one entry, init, step and backend share; every other bound is the row's own ("Per-row bounds").
The `ci-states.txt` rows ran on twelve fixtures. Nine of those fixtures remain, alongside the four of the queue cap and read gap and the two readiness fixtures. The `deep` depth checks their properties through `<p>OnFixtures`, from the fixtures module's `init`.

| Original row | Label | Fault | Flags | Registered | Selector | Bound |
| --- | --- | --- | --- | --- | --- | --- |
| `ci-states.txt:1` | `ci-holds` | | `--invariants` S6 `noRaceInOneTransition` | `<p>OnFixtures` for S6, `noRaceInOneTransition` and N2 | checks, `init`, `step`, TLC | hold group |
| `ci-states.txt:2` | `ci-staleBecomesCurrent` | | `--temporal=staleBecomesCurrent` | `staleBecomesCurrentOnFixtures` | checks, `init`, `step`, TLC | 12,900 s |
| `ci-states.txt:3` | `ci-holderEventuallyReleased` | | `--temporal=holderEventuallyReleased` | `holderEventuallyReleasedOnFixtures` | checks, `init`, `step`, TLC | 12,900 s |
| `ci-states.txt:4` | `ci-readyReachesQueue` | | `--temporal=readyReachesQueue` | `readyReachesQueueOnFixtures` | checks, `init`, `step`, TLC | 12,900 s |
| `ci-states.txt:5` | `ci-topReachesQueue` | | `--temporal=topReachesQueue` | `topReachesQueueOnFixtures` | checks, `init`, `step`, TLC | 12,900 s |
| `faults.txt:1` | `fault-approval-only` | `approval-only` | `--invariant=holdersReady` | fault `approval-only-deep` on `holdersReadyDeep` | deep, `init`, `step`, TLC | 140 s |
| `faults.txt:2` | `fault-window-dequeues` | `window-dequeues` | `--invariant=windowNeverDequeues` | fault `window-dequeues-deep` on `windowNeverDequeuesDeep` | deep, `init`, `step`, TLC | 180 s |
| `faults.txt:3` | `fault-unread-as-none` | `unread-as-none` | `--invariant=entryRespectsCurrent` | fault `unread-as-none-deep` on `entryRespectsCurrentDeep` | deep, `init`, `step`, TLC | 440 s |
| `faults.txt:4` | `fault-ignore-conflicts` | `ignore-conflicts` | `--invariant=holdersConflict` | fault `ignore-conflicts-deep` on `holdersConflictDeep` | deep, `init`, `step`, TLC | 140 s |
| `faults.txt:5` | `fault-own-push-only` | `own-push-only` | `--temporal=staleBecomesCurrent` | fault `own-push-only-deep` on `staleBecomesCurrentDeep` | deep, `init`, `step`, TLC | 4,820 s |
| `faults.txt:6` | `fault-shared-head-per-member` | `shared-head-per-member` | `--temporal=topReachesQueue` | fault `shared-head-per-member-deep` on `topReachesQueueDeep` | deep, `init`, `step`, TLC | 54,000 s |
| `h-ac.txt:1` | `h-init` | | `--init=init --max-steps=0 --invariant=holdersInvariant` | `holdersInvariantAtInit` | deep, `init`, Apalache, 0 steps | 13,680 s |
| `h-ac.txt:2` | `h-implies` | | `--init=holdersInit --max-steps=0 --invariants holdersReady holdersHigher holdersConflict highestNeverHeld windowNeverDequeues` | `<p>FromHoldersStart` for those five and the added `queuedConflictNeverFree` | deep, `holdersInit`, Apalache, 0 steps | 13,680 s each |
| `h-enter.txt:1` | `h-step-enter` | | `--init=holdersInit --step=stepEnter --max-steps=1 --invariant=holdersInvariant` | `holdersInvariantStepEnter` | deep, `holdersInit`, `stepEnter`, Apalache, 1 step | 13,680 s |
| `h-environment.txt:1` | `h-step-environment` | | `--init=holdersInit --step=stepEnvironment --max-steps=1 --invariant=holdersInvariant` | `holdersInvariantStepEnvironment` | deep, `holdersInit`, `stepEnvironment`, Apalache, 1 step | 13,680 s |
| `h-evaluate.txt:1` | `h-step-evaluate` | | `--init=holdersInit --step=stepEvaluate --max-steps=1 --invariant=holdersInvariant` | `holdersInvariantStepEvaluate` | deep, `holdersInit`, `stepEvaluate`, Apalache, 1 step | 13,680 s |
| `h-queue.txt:1` | `h-step-queue` | | `--init=holdersInit --step=stepQueue --max-steps=1 --invariant=holdersInvariant` | `holdersInvariantStepQueue` | deep, `holdersInit`, `stepQueue`, Apalache, 1 step | 13,680 s |
| `h-reconcile.txt:1` | `h-step-reconcile` | | `--init=holdersInit --step=stepReconcile --max-steps=1 --invariant=holdersInvariant` | `holdersInvariantStepReconcile` | deep, `holdersInit`, `stepReconcile`, Apalache, 1 step | 13,680 s |
| `h-stutter.txt:1` | `h-step-stutter` | | `--init=holdersInit --step=stepStutter --max-steps=1 --invariant=holdersInvariant` | `holdersInvariantStepStutter` | deep, `holdersInit`, `stepStutter`, Apalache, 1 step | 13,680 s |
| `holderEventuallyReleased.txt:1` | `holderEventuallyReleased` | | `--temporal=holderEventuallyReleased` | `holderEventuallyReleasedDeep` | deep, `init`, `step`, TLC | 81,000 s |
| `holds.txt:1` | `holds` | | `--invariants` S6 `noRaceInOneTransition` | `<p>Deep` for S6, `noRaceInOneTransition` and N2 | deep, `init`, `step`, TLC | none: no TLC hold run; their induction proofs' own bounds |
| `ind-ac.txt:1` | `ind-init` | | `--init=init --max-steps=0 --invariant=inductiveInvariant` | `inductiveInvariantAtInit` | deep, `init`, Apalache, 0 steps | 410 s |
| `ind-ac.txt:2` | `ind-implies` | | `--init=inductiveInit --max-steps=0 --invariants` S6 | `<p>FromInductiveStart` for S6 and N2 | deep, `inductiveInit`, Apalache, 0 steps | 2,200 s each |
| `ind-b-control.txt:1` | `ind-step-approval-only` | `approval-only` | `--init=inductiveInit --step=step --max-steps=1 --invariant=inductiveInvariant` | fault `approval-only-inductive-step` on `inductiveInvariantStep` | deep, `inductiveInit`, `step`, Apalache, 1 step | 18,720 s |
| `ind-b.txt:1` | `ind-step` | | `--init=inductiveInit --step=step --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStep` | deep, `inductiveInit`, `step`, Apalache, 1 step | 28,800 s |
| `ind-enter.txt:1` | `ind-step-enter` | | `--init=inductiveInit --step=stepEnter --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepEnter` | deep, `inductiveInit`, `stepEnter`, Apalache, 1 step | 16,200 s |
| `ind-environment.txt:1` | `ind-step-environment` | | `--init=inductiveInit --step=stepEnvironment --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepEnvironment` | deep, `inductiveInit`, `stepEnvironment`, Apalache, 1 step | 16,200 s |
| `ind-evaluate.txt:1` | `ind-step-evaluate` | | `--init=inductiveInit --step=stepEvaluate --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepEvaluate` | deep, `inductiveInit`, `stepEvaluate`, Apalache, 1 step | 16,200 s |
| `ind-queue.txt:1` | `ind-step-queue` | | `--init=inductiveInit --step=stepQueue --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepQueue` | deep, `inductiveInit`, `stepQueue`, Apalache, 1 step | 16,200 s |
| `ind-reconcile.txt:1` | `ind-step-reconcile` | | `--init=inductiveInit --step=stepReconcile --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepReconcile` | deep, `inductiveInit`, `stepReconcile`, Apalache, 1 step | 16,200 s |
| `ind-stutter.txt:1` | `ind-step-stutter` | | `--init=inductiveInit --step=stepStutter --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepStutter` | deep, `inductiveInit`, `stepStutter`, Apalache, 1 step | 16,200 s |
| `k1.txt:1` | `temporal-k1` | | `--step=stepWithin1 --temporal=`T4 | `<p>WithinOne` for T4 | deep, `init`, `stepWithin1`, TLC | 18,690 s each |
| `k2.txt:1` | `temporal-k2` | | `--step=stepWithin2 --temporal=`T4 | `<p>WithinTwo` for T4 | deep, `init`, `stepWithin2`, TLC | 23,400 s each |
| `race.txt:1` | `race-depth-one` | | `--init=boundedInit --step=depthOne --invariant=noRace` | `noRaceInDepthOne`, a hold | race, `boundedInit`, `depthOne`, TLC | hold group |
| `race.txt:2` | `race-depth-two` | | `--init=boundedInit --step=depthTwo --invariant=noRace` | `noRaceInDepthTwo`, a violate | race, `boundedInit`, `depthTwo`, TLC | 60 s |
| `race.txt:3` | `safety-depth-three` | | `--init=boundedInit --step=depthThree --invariants` S6 | `<p>InDepthThree` for S6 and N2 | race, `boundedInit`, `depthThree`, TLC | hold group |
| `readyReachesQueue.txt:1` | `readyReachesQueue` | | `--temporal=readyReachesQueue` | `readyReachesQueueDeep` | deep, `init`, `step`, TLC | 81,000 s |
| `rest.txt:1` | `staleWithoutEvaluator` | | `--temporal=staleWithoutEvaluator` | `staleWithoutEvaluatorDeep`, a temporal violate | deep, `init`, `step`, TLC | 5,720 s |
| `rest.txt:2` | `staleWithoutReconcile` | | `--temporal=staleWithoutReconcile` | `staleWithoutReconcileDeep`, a temporal violate | deep, `init`, `step`, TLC | 2,970 s |
| `rest.txt:3` | `holderWithoutEvaluator` | | `--temporal=holderWithoutEvaluator` | `holderWithoutEvaluatorDeep`, a temporal violate | deep, `init`, `step`, TLC | 4,740 s |
| `rest.txt:4` | `readyWithoutMerger` | | `--temporal=readyWithoutMerger` | `readyWithoutMergerDeep`, a temporal violate | deep, `init`, `step`, TLC | 1,140 s |
| `rest.txt:5` | `topWithoutMerger` | | `--temporal=topWithoutMerger` | `topWithoutMergerDeep`, a temporal violate | deep, `init`, `step`, TLC | 1,160 s |
| `rest.txt:6` | `noRace` | | `--invariant=noRace` | `noRaceDeep`, a violate | deep, `init`, `step`, TLC | 140 s |
| `rest.txt:7` | `noRaceInTwoTransitions` | | `--invariant=noRaceInTwoTransitions` | `noRaceInTwoTransitionsDeep`, a violate | deep, `init`, `step`, TLC | 120 s |
| `rest.txt:8` | `someEntered` | | `--no-invariant --observation=someEntered` | `someEnteredDeep`, a witness | deep, `init`, `step`, TLC | 120 s |
| `rest.txt:9` | `someHeld` | | `--no-invariant --observation=someHeld` | `someHeldDeep`, a witness | deep, `init`, `step`, TLC | 140 s |
| `rest.txt:10` | `someFreed` | | `--no-invariant --observation=someFreed` | `someFreedDeep`, a witness | deep, `init`, `step`, TLC | 1,140 s |
| `rest.txt:11` | `someLanded` | | `--no-invariant --observation=someLanded` | `someLandedDeep`, a witness | deep, `init`, `step`, TLC | 170 s |
| `scenarios.txt:1` | `scenario-failed-holder` | | `--init=scenarioInit --step=failedHolderStep --temporal=`T3 | `<p>OnFailedHolder` for T3 and the added `topReachesQueue` | scenarios, `scenarioInit`, `failedHolderStep`, TLC | 60 s each |
| `scenarios.txt:2` | `scenario-queue-only` | | `--init=queueOnlyInit --step=queueOnlyStep --temporal=`T3 | `<p>OnQueueOnly` for T3 and the added `topReachesQueue` | scenarios, `queueOnlyInit`, `queueOnlyStep`, TLC | 70 s each |
| `shared-k3.txt:1` | `fault-shared-head-per-member-k3` | `shared-head-per-member` | `--step=stepWithin3 --temporal=topReachesQueue` | fault `shared-head-per-member-within-three` on `topReachesQueueWithinThree`, also registered as the row's unfaulted baseline | deep, `init`, `stepWithin3`, TLC | fault 26,040 s; baseline 23,400 s |
| `shared-k4.txt:1` | `fault-shared-head-per-member-k4` | `shared-head-per-member` | `--step=stepWithin4 --temporal=topReachesQueue` | fault `shared-head-per-member-within-four` on `topReachesQueueWithinFour`, also registered as the row's unfaulted baseline | deep, `init`, `stepWithin4`, TLC | fault 46,800 s; baseline 23,400 s |
| `stack-native.txt:1` | `stack-holds` | | `--init=stackInit --invariants` S6 `stackNeverHoldsItself noRaceInOneTransition` | `<p>OnStacks` for those eight | checks, `stackInit`, `step`, TLC | hold group |
| `stack-native.txt:2` | `stack-topReachesQueue` | | `--init=stackInit --temporal=topReachesQueue` | `topReachesQueueOnStacks` | checks, `stackInit`, `step`, TLC | 12,900 s |
| `stack-native.txt:3` | `stack-fault-no-inheritance` | `no-inheritance` | `--init=stackInit --temporal=topReachesQueue` | fault `no-inheritance-on-stacks` on `topReachesQueueOnStacks` | checks, `stackInit`, `step`, TLC | 130 s |
| `stack-native.txt:4` | `stack-fault-same-stack-alias` | `same-stack-alias` | `--init=stackInit --invariant=stackNeverHoldsItself` | fault `same-stack-alias-on-stacks` on `stackNeverHoldsItselfOnStacks` | checks, `stackInit`, `step`, TLC | 1,800 s |
| `stack-native.txt:5` | `stack-fault-same-stack-alias-top` | `same-stack-alias` | `--init=stackInit --temporal=topReachesQueue` | fault `same-stack-alias-deadlock-on-stacks` on `topReachesQueueOnStacks` | checks, `stackInit`, `step`, TLC | 12,900 s |
| `stack-native.txt:6` | `stack-fault-per-layer-rank` | `per-layer-rank` | `--init=stackInit --invariant=holdersHigher` | fault `per-layer-rank-on-stacks` on `holdersHigherOnStacks` | checks, `stackInit`, `step`, TLC | 1,800 s |
| `stack-native.txt:7` | `stack-fault-no-stacks` | `no-stacks` | `--init=stackInit --invariant=stackNeverHoldsItself` | fault `no-stacks-on-stacks` on `stackNeverHoldsItselfOnStacks` | checks, `stackInit`, `step`, TLC | 1,800 s |
| `stack-native.txt:8` | `stack-fault-top-layer-only` | `top-layer-only` | `--init=stackInit --invariant=entryRespectsCurrent` | fault `top-layer-only-on-stacks` on `entryRespectsCurrentOnStacks` | checks, `stackInit`, `step`, TLC | 1,800 s |
| `stack-native.txt:9` | `stack-temporal` | | `--init=stackInit --temporal=`T4 | `<p>OnStacks` for T4; `topReachesQueueOnStacks` is shared with `stack-native.txt:2` | checks, `stackInit`, `step`, TLC | 12,900 s each |
| `staleBecomesCurrent.txt:1` | `staleBecomesCurrent` | | `--temporal=staleBecomesCurrent` | `staleBecomesCurrentDeep` | deep, `init`, `step`, TLC | 81,000 s |
| `topReachesQueue.txt:1` | `topReachesQueue` | | `--temporal=topReachesQueue` | `topReachesQueueDeep` | deep, `init`, `step`, TLC | 81,000 s |

Two rows share one target: `stack-native.txt:2` and `stack-native.txt:9` both check `topReachesQueue` from `stackInit` with the same step and backend, so both map to `topReachesQueueOnStacks`.
No other two rows share a target.

The property lists of six rows also owe each property added since they were written, and the table registers each:

- `holds`, the full environment's combined hold row, owes N2: `<p>Deep`.

- `safety-depth-three` and `ind-implies` owe N2: `<p>InDepthThree` and `<p>FromInductiveStart`.

- `h-implies` owes `queuedConflictNeverFree`, which `holdersInvariant` now carries: `queuedConflictNeverFreeFromHoldersStart`.

- The scenario rows owe `topReachesQueue`.

- The seven remaining original faults with an observation matrix ran it on the fixtures, at the default fault bound of 1,800 seconds. At `deep` each runs there as `<fault>-on-fixtures`, a fault on `<p>OnFixtures` with that matrix and that bound ("Planted faults").

**Every census row keeps its target.**
Each of the 63 rows above maps to the same property and selector as before, and each but `holds.txt:1` to the same bound; the shared target of `stack-native.txt:2` and `:9` is unchanged.
The holds of `holds.txt:1` have no TLC hold run, so no hold-group bound: their unpatched results come from their induction proofs, each at its own bound ("Results from induction and from TLC").

**Every deep check of `24137c8d` keeps its selector and bound.** Beside the census rows, `24137c8d` checked the original properties without a stage at `deep`, by the simulator on `merge_window_full` and by TLC on `merge_window_deep`, with their faults, at the depth's bounds. Each of those 81 checks runs at `deep` in this revision, by its name or by an alias of the same definition, in the same stage, on the same main file, module, init and step, with no smaller bound, heap or worker count, except that the holds' unpatched `exhaustive` checks come from their induction proofs on that module, not from TLC ("Results from induction and from TLC"):

- The 12 original non-temporal holds, 2 violates and 8 witnesses keep their names and no stage, with `depths: ["deep"]`, and the three holds of the queue cap and the read gap and `someGaveWay` are registered the same way. Their simulations keep 50,000 samples of 30 steps, now with 6,300 s each; their holds' `exhaustive` rows now come from their induction proofs, in place of the depth's hold group; the violates keep 60 s and the witnesses 240 s.
- The three temporal holds and six temporal violates that `24137c8d` checked at `deep` on `merge_window_deep` at the depth's 600-second temporal bound run there as their `<p>Deep` census aliases, with that bound or a larger one (600 s to 81,000 s).
- The 7 remaining original faults of a non-temporal property that ran there keep their names on the original properties, both stages, the 300-second fault bound and the matrices of three of them, and the three of the queue cap and the read gap run the same way; `shared-head-per-member`, `no-inheritance` and `same-stack-alias-deadlock`, whose property `topReachesQueue` now names a fast instance, run on `topReachesQueueDeep` as `<fault>-at-deep` at 300 s, with `shared-head-per-member`'s matrix.
- The original four code faults and four Go properties remain registered.

The fast check reaches these properties through their `<p>AtCi` aliases instead ("The fast check at `ci`").

**New obligations of the queue cap, the tail removal and the read gap**, each at `deep`:

- The full environment's holds take `capRespectedDeep`, `capByRankDeep` and `giveWayOnlyPastReadGapDeep`, whose unpatched rows come from their induction proofs as the other `<p>Deep` holds' do ("Results from induction and from TLC"), with the witness `someGaveWayDeep` (the depth's 240-second witness bound).
- The fixtures' hold group from `init` takes `<p>OnFixtures` of the three new holds; `init` holds the four new fixtures.
- A new hold group from `capGapInit`, the four new fixtures alone: `capRespectedOnCapGap`, `capByRankOnCapGap`, `giveWayOnlyPastReadGapOnCapGap` and `windowNeverDequeuesOnCapGap` (hold group), with the witness `someGaveWayOnCapGap` (240 s) and the faults `no-cap-on-cap-gap`, `cap-lowest-first-on-cap-gap` and `early-give-way-on-cap-gap` (1,800 s each, the default fault bound the fixture faults were registered with).
- `race_bounds`' `depthThree` group takes `<p>InDepthThree` of the three new holds.
- The step's seventh part, the tail removal: `inductiveInvariantStepRemoveTail` (16,200 s, 200 GiB) and `holdersInvariantStepRemoveTail` (13,680 s, 200 GiB), the bounds and heaps of the other parts, none of their own.
- The inductive invariants carry the new fields in their typing lemmas (`factsTyped`, `bookkeepingTyped`, `verdictSound`), and their starts choose them; `postsOfOnePass` compares the posts with `postAll`, which applies the cap and the give-way.
- The primary candidate's implications of the queue cap's and the read gap's holds and the race's minimality: `capRespectedFromInductiveStart`, `capByRankFromInductiveStart`, `giveWayOnlyPastReadGapFromInductiveStart` and `noRaceInOneTransitionFromInductiveStart` (deep, `inductiveInit`, Apalache, 0 steps; 2,200 s and 60 GiB each, the bound and heap of the other `<p>FromInductiveStart` rows). Each aliases its property and adds no lemma for it.

  With them, each of the twelve non-temporal holds of the three-request instance has three kinds of induction row: `inductiveInvariantAtInit`, the seven parts of `inductiveInvariantStep`, and its own `<p>FromInductiveStart`, which the hold's `induction` and its `<p>Deep` alias's name; `inductiveInvariantStep`, the whole step, keeps a row of its own. The race's row covers both `noRaceInOneTransition` and `noRaceInOneTransitionDeep`, one definition on this instance. The four-request `race_bounds` rows and the fixtures' `noRaceInOneTransitionOnFixtures` and `noRaceInOneTransitionOnStacks` check other instances and stay as registered.

  None of these rows has passed. The full environment's 24 holds take their unpatched `exhaustive` rows from these proofs, and the row `holds:merge_window_deep.qnt:merge_window_deep` runs no TLC hold search: each fault on those holds still runs TLC and reads the hold's induction aggregate of the same row as its unpatched baseline (the fault step's `MODEL_BASELINES` in `.github/ci/model-checks.yaml`, which `.github/scripts/model-results.py patched` requires; "Results from induction and from TLC").

The two start controls of the Apalache rows are registered too:

- **Induction start nonvacuity**: `noRaceFromInductiveStart`, a `violate` of `noRace` from `inductiveInit` (deep, Apalache, 0 steps, 150 s).
  It must find a counterexample to show that `inductiveInit` admits a state and an implication from that start is not vacuous. With `earlyPrefix`, such a counterexample has counter 2 or 3.
  Historical result: violated as required, in 72 s with a 12 GiB heap; this is not a new run of the repaired predicate.

- **Holders start nonvacuity**: `holdersStartIsEmpty`, a `violate` from `holdersInit` (deep, Apalache, 0 steps, 13,680 s) of a predicate that every state violates.
  It finds a counterexample exactly when `holdersInit` admits a state, so an empty start fails it.
  No result is recorded yet.

Each stack and order fault must still reproduce its original failure on its fixture.
`no-inheritance` deadlocks `topReachesQueue` on `stack-rank`, and `same-stack-alias` deadlocks `shared-layer` for both `stackNeverHoldsItself` and `topReachesQueue`.
`no-cap` violates `capRespected` on `cap-full`, `cap-lowest-first` violates `capByRank` on `cap-rank`, and `early-give-way` violates `giveWayOnlyPastReadGap` on `give-way`.
The `stackInit` and `capGapInit` rows narrow each fault to its file's fixtures, as the original rows did; the selector contract has no init of one fixture, so the counterexample's `envSlice` shows which fixture it came from.

Two original invocations were not check rows, and the manifest registers neither:

- The `noStuckTop` search with `shared-head-per-member`: a simulation of `merge_window_deep` with `stepWithin3`, 200,000 samples of at most 14 steps.
  A per-row init and step exist only in the exhaustive stage, so the shared runner cannot take this simulation's step.
  Its results are history ("With `stepWithin(K)`" under "Measurements of earlier revisions"), and the exhaustive rows `topReachesQueueWithinThree` and `shared-head-per-member-within-three` check the same fault on the same step.

- The call that wrote the saved race, a replay fixture and no check ("Trace contract for the Go replays").

### Results from induction and from TLC

The full environment's unpatched TLC hold search is replaced with induction proofs at the same instance.
The manifest gives 24 holds an `induction` ([the archived entry's parts](#archived-runner-inventory-at-the-first-parent)): the 12 non-temporal holds that name `depths: ["deep"]` and no stage, `entryRespectsCurrent` to `giveWayOnlyPastReadGap`, and their 12 `<p>Deep` aliases on `merge_window_deep.qnt`.
No other property has one, and no property, fault, selector, bound, heap or check was added, removed or renamed for them.

At `deep`, the unpatched `exhaustive` row of each of the 24 holds comes from its three kinds of proof, each an Apalache row of `merge_window_deep`: `inductiveInvariantAtInit`, that `init` meets `inductiveInvariant`; the seven step parts, that each keeps it in one step from `inductiveInit`; and the hold's own `<p>FromInductiveStart`, that it gives the hold.
The seven parts are exactly `step`'s union (`merge_window_deep.qnt` lines 46 to 58).
`step` (lines 46 to 49) takes one of `W::environment`, `W::evaluate`, `W::reconcile`, `W::enterAny`, `queueResult`, `W::removeTail` and `W::stutter`, with the counter's update; `stepEnvironment`, `stepEvaluate`, `stepReconcile`, `stepEnter`, `stepQueue`, `stepRemoveTail` and `stepStutter` (lines 52 to 58) each take one of those seven actions with the same update, `nextTransitions` (line 51).
`inductiveInvariantStep`, the proof of the whole `step`, is in no hold's `induction` and keeps its own row with its fault `approval-only-inductive-step`, as the `holdersInvariant*` rows, `holdersStartIsEmpty` and `noRaceFromInductiveStart` keep theirs.

The row `holds:merge_window_deep.qnt:merge_window_deep` holds the 24 holds and their faults.
It runs their 20 proofs, each once, before the holds' faults, and has no combined TLC hold run.
No proof forms a row of its own: each runs in the row of the first hold that names it, which is this one.
So this row's Job takes the step proofs' 200 GiB heap, and with its setup the row needs 358,010 s: it continues across Jobs, and each Apalache proof runs whole in one Job ([Continuation](../README.md#continuation)).

Every planted fault of those holds still runs TLC from `init` and `step` of `merge_window_deep` on its patched tree, at its bound: the depth's 300-second fault bound, or the fault's own `timeout` where it names one.
Each reads its hold's induction aggregate as its unpatched `exhaustive` baseline, so it runs once that aggregate passed in the same row and run (`MODEL_BASELINES`, `.github/scripts/model-results.py patched`).
The `deep` simulator still samples the 12 holds without a stage, and their faults, on `merge_window_full`; a sample passes no property.
Every other check keeps its checker: each fault observation keeps its stage, TLC for an `exhaustive` one and the simulator for a `simulate` one, and every temporal property, the race's shortest trace (the violates `noRaceInTwoTransitions`, `noRaceInTwoTransitionsDeep` and `noRaceInDepthTwo`, with `noRace` and `noRaceDeep`) and every small-instance hold group (`<p>OnFixtures`, `<p>OnStacks`, `<p>OnCapGap`, `<p>InDepthThree` and `noRaceInDepthOne`) keep TLC.

A missing, failed or timed-out proof leaves the hold at NORESULT, naming the first proof that did not pass, and so leaves each of its faults at NORESULT.
The hold's row is never FAIL: a proof that does not pass is no counterexample to the hold, and the proof's own row carries its failure or missing result.
No proof has passed yet.
The one-step 200 GiB `inductiveInvariantStepRemoveTail` checks ended in capacity failures of the backend ("Induction predicate and finite carriers"), and no other step row has given a result ("Other runs" under "Measurements of earlier revisions").

In the table below, P7 is `inductiveInvariantStepEnvironment`, `inductiveInvariantStepEvaluate`, `inductiveInvariantStepReconcile`, `inductiveInvariantStepEnter`, `inductiveInvariantStepQueue`, `inductiveInvariantStepRemoveTail` and `inductiveInvariantStepStutter`, in that order: the `steps` of each hold's `induction`.

| Hold | `init` proof | `steps` proofs | `implies` proof |
| --- | --- | --- | --- |
| `entryRespectsCurrent` | `inductiveInvariantAtInit` | P7 | `entryRespectsCurrentFromInductiveStart` |
| `entryRespectsCurrentDeep` | `inductiveInvariantAtInit` | P7 | `entryRespectsCurrentFromInductiveStart` |
| `holdersReady` | `inductiveInvariantAtInit` | P7 | `holdersReadyFromInductiveStart` |
| `holdersReadyDeep` | `inductiveInvariantAtInit` | P7 | `holdersReadyFromInductiveStart` |
| `holdersHigher` | `inductiveInvariantAtInit` | P7 | `holdersHigherFromInductiveStart` |
| `holdersHigherDeep` | `inductiveInvariantAtInit` | P7 | `holdersHigherFromInductiveStart` |
| `holdersConflict` | `inductiveInvariantAtInit` | P7 | `holdersConflictFromInductiveStart` |
| `holdersConflictDeep` | `inductiveInvariantAtInit` | P7 | `holdersConflictFromInductiveStart` |
| `highestNeverHeld` | `inductiveInvariantAtInit` | P7 | `highestNeverHeldFromInductiveStart` |
| `highestNeverHeldDeep` | `inductiveInvariantAtInit` | P7 | `highestNeverHeldFromInductiveStart` |
| `windowNeverDequeues` | `inductiveInvariantAtInit` | P7 | `windowNeverDequeuesFromInductiveStart` |
| `windowNeverDequeuesDeep` | `inductiveInvariantAtInit` | P7 | `windowNeverDequeuesFromInductiveStart` |
| `stackNeverHoldsItself` | `inductiveInvariantAtInit` | P7 | `stackNeverHoldsItselfFromInductiveStart` |
| `stackNeverHoldsItselfDeep` | `inductiveInvariantAtInit` | P7 | `stackNeverHoldsItselfFromInductiveStart` |
| `queuedConflictNeverFree` | `inductiveInvariantAtInit` | P7 | `queuedConflictNeverFreeFromInductiveStart` |
| `queuedConflictNeverFreeDeep` | `inductiveInvariantAtInit` | P7 | `queuedConflictNeverFreeFromInductiveStart` |
| `noRaceInOneTransition` | `inductiveInvariantAtInit` | P7 | `noRaceInOneTransitionFromInductiveStart` |
| `noRaceInOneTransitionDeep` | `inductiveInvariantAtInit` | P7 | `noRaceInOneTransitionFromInductiveStart` |
| `capRespected` | `inductiveInvariantAtInit` | P7 | `capRespectedFromInductiveStart` |
| `capRespectedDeep` | `inductiveInvariantAtInit` | P7 | `capRespectedFromInductiveStart` |
| `capByRank` | `inductiveInvariantAtInit` | P7 | `capByRankFromInductiveStart` |
| `capByRankDeep` | `inductiveInvariantAtInit` | P7 | `capByRankFromInductiveStart` |
| `giveWayOnlyPastReadGap` | `inductiveInvariantAtInit` | P7 | `giveWayOnlyPastReadGapFromInductiveStart` |
| `giveWayOnlyPastReadGapDeep` | `inductiveInvariantAtInit` | P7 | `giveWayOnlyPastReadGapFromInductiveStart` |

### Per-row bounds

A non-temporal TLC hold names no bound of its own: the holds of one entry, init, step and backend share one run under the `deep` depth's `hold` bound, 17,200 seconds, which the shared run's step writes as its explicit `--timeout` ([native-checks.md](native-checks.md)).
The 24 holds with `induction` have no such run: each of their proofs keeps its own bound below, and each of their faults its own ("Results from induction and from TLC").
Every other selector row and selector fault names its bound from the archived run of the same check ("Measurements of earlier revisions"), by one rule.
The bound is twice the archived wall time, scaled by the archived run's parallelism over the 4 workers the rows were registered with where the run had more, rounded up to 10 seconds, and at least 60 seconds. The `deep` depth gives them 8 workers, so each bound is the same or more than the rule asks of the run there.
The parallelism is the run's TLC worker count, or 13 for the `stepWithin(K)` runs, whose record says TLC's liveness checks kept 7 to 13 cores busy; an Apalache run had one solver thread.
For a run that gave no result, the rule applies to the time it was stopped at, which is a lower bound of the need, not a measured need.
A row with no archived run of its own takes the bound named in the table below.
The margin is the factor of 2 over the archived time.
No bound was lowered to fit a budget, and no sample count, step count or fairness changed. The worker count and heap are the `deep` depth's, 8 workers and 16 GiB where the rows had 4 and 8 GiB, except that each Apalache row names the heap of its archived run (below).

| Rows | Bound | Archived run | Computation |
| --- | --- | --- | --- |
| `staleBecomesCurrentDeep`, `holderEventuallyReleasedDeep`, `readyReachesQueueDeep`, `topReachesQueueDeep` | 81,000 s | None of their own. The full environment's hold run, which explores the same states, gave no result at 1,800 s with 90 workers | 2 × 1,800 × 90/4, a lower bound |
| `<p>OnFixtures` temporal holds | 12,900 s each | The `ci-states.txt` rows' bound, twice the longest single-fixture liveness run (6,449 s) | 2 × 6,449 |
| the seven remaining `<fault>-on-fixtures` faults | 1,800 s each | None of their own on the fixtures | the default fault bound the original faults ran with there |
| `staleWithoutEvaluatorDeep`, `staleWithoutReconcileDeep`, `holderWithoutEvaluatorDeep`, `readyWithoutMergerDeep`, `topWithoutMergerDeep` | 5,720; 2,970; 4,740; 1,140; 1,160 s | 381, 198, 316, 76 and 77 s with 30 workers | 2 × t × 30/4 |
| `noRaceDeep`, `noRaceInTwoTransitionsDeep` | 140; 120 s | 9 and 8 s with 30 workers | 2 × t × 30/4 |
| `someEnteredDeep`, `someHeldDeep`, `someFreedDeep`, `someLandedDeep` | 120; 140; 1,140; 170 s | 8, 9, 76 and 11 s with 30 workers | 2 × t × 30/4 |
| `own-push-only-deep`, `approval-only-deep`, `window-dequeues-deep`, `unread-as-none-deep`, `ignore-conflicts-deep` | 4,820; 140; 180; 440; 140 s | 321, 9, 12, 29 and 9 s with 30 workers | 2 × t × 30/4 |
| `shared-head-per-member-deep` | 54,000 s | No result at 3,600 s with 30 workers | 2 × 3,600 × 30/4, a lower bound |
| `<p>WithinOne` | 18,690 s each | The four temporal holds together held in 47.9 min (2,874 s) | 2 × 2,874 × 13/4 |
| `<p>WithinTwo` | 23,400 s each | No result at 3,600 s | 2 × 3,600 × 13/4, a lower bound |
| `topReachesQueueWithinThree`, `topReachesQueueWithinFour` | 23,400 s each | No TLC run of the sound model; each state graph holds `stepWithin2`'s, which gave no result at 3,600 s | as `<p>WithinTwo`, a lower bound |
| `shared-head-per-member-within-three` | 26,040 s | Caught at 4,006 s with 90 workers | 2 × 4,006 × 13/4 [Inference: the record names 7 to 13 busy cores for K = 1 and 2 only] |
| `shared-head-per-member-within-four` | 46,800 s | No result at 7,200 s with 90 workers | 2 × 7,200 × 13/4, a lower bound |
| `inductiveInvariantAtInit` | 410 s | Historically held in 201 s; not a pass of the current predicate | 2 × 201 |
| `<p>FromInductiveStart` | 2,200 s each | Historically the six safety properties together held in 1,096 s; not a pass of the current predicate; N2 and the four rows of the queue cap, the read gap and the race's minimality have no run of their own | 2 × 1,096: each row checks one invariant after the same start |
| `noRaceFromInductiveStart` | 150 s | Violated in 72 s | 2 × 72 |
| `inductiveInvariantStep` | 28,800 s | No result at 4 h | 2 × 14,400, a lower bound |
| `inductiveInvariantStep<part>` | 16,200 s each | No result at 2 h 15 min | 2 × 8,100, a lower bound |
| `approval-only-inductive-step` | 18,720 s | No result at 2 h 36 min | 2 × 9,360, a lower bound |
| `holdersInvariantAtInit`, `holdersInvariantStep<part>` | 13,680 s each | No result at 1 h 54 min, and at 1 h 51 min to 1 h 54 min for the parts | 2 × 6,840, a lower bound |
| `<p>FromHoldersStart`, `holdersStartIsEmpty` | 13,680 s each | None of their own; the six step checks from `holdersInit` were still checking that start when they were stopped, at 1 h 51 min to 1 h 54 min | 2 × 6,840, a lower bound |
| `same-stack-alias-deadlock-on-stacks` | 12,900 s | None of its own | the temporal bound of the property it patches |
| `no-inheritance-on-stacks` | 130 s | `topReachesQueue` under the rule before inheritance failed on `stack-rank` in 64 s over the twelve fixtures, 4 workers | 2 × 64 |
| `<p>OnStacks` temporal holds | 12,900 s | None from `stackInit` | the temporal bound they were registered with, now their own `timeout` |
| the five safety faults on stacks | 1,800 s | None from `stackInit` | the default bound they were registered with, now their own `timeout` |
| `noRaceInDepthTwo` | 60 s | 8 s with 4 workers | 2 × 8, raised to the 60-second floor |
| `<p>OnFailedHolder` | 60 s each | The three temporal properties together held in 10 s with 4 workers; the added `topReachesQueue` has no run of its own | 2 × 10, raised to the 60-second floor |
| `<p>OnQueueOnly` | 70 s each | The three together held in 32 s with 4 workers; the added `topReachesQueue` has no run of its own | 2 × 32 |

Each Apalache row names, as its `heap`, the heap of the archived run of the same obligation, so that its build Job reserves it (see the source commit's README, "Apalache"):

| Rows | Heap | Archived run |
| --- | --- | --- |
| `inductiveInvariantAtInit` | 40 GiB | development box, 40 GiB, historically held in 201 s before the invariant repair |
| `<p>FromInductiveStart` | 60 GiB each | development box, 60 GiB, historically held in 1,096 s before the invariant repair |
| `noRaceFromInductiveStart` | 12 GiB | build Job, 12 GiB, violated in 72 s |
| `inductiveInvariantStep`, `inductiveInvariantStep<part>`, `approval-only-inductive-step` through its property | 200 GiB | build Jobs, 200 GiB, no result |
| `holdersInvariantAtInit`, `<p>FromHoldersStart`, `holdersStartIsEmpty`, `holdersInvariantStep<part>` | 200 GiB | build Jobs, 200 GiB, no result; `holdersStartIsEmpty` has no run of its own and takes the heap of the run of its start |

The `deep` depth's simulations have 6,300 seconds each (`depths.deep.simulate.timeout`): 2,000 samples of 30 steps of `merge_window_full` took 132 s in a development pod on 2026-12-06, 16 samples a second, so 50,000 take about 3,135 s, and the bound is twice that.

## Planted faults

Each model patch in `faults/`, every one but the `code-*.patch` files of the Go replays, is a repository-root `-p1` diff that changes only one action call's `Faults` argument in `merge_window.qnt`: `evaluateWith`, `reconcileWith` or `enterWith`. Each sets one false-by-default field of the `Faults` record, which the sound call passes as `SOUND`. No patch changes a definition that a property reads, and no property reads a fault argument. The runner applies each one in a scratch tree of its own.

No patch changes a start. `startState` posts with the sound rule whatever `evaluate` passes (`postAll` reads `verdictsOf`, which passes `SOUND`), so every fault tree starts the fast instances from the literals of `merge_window_fast_starts.qnt`, each equal to the start the patched model computes ("Literal starts"). If a fault ever needs a different start, it patches its own literal and never makes `init` reach the evaluator again: an `init` that computes its start brings back the walk of the whole evaluator in each of that fault's transpiles.

| Fault (patch) | Field | Named property | What it restores or breaks |
| --- | --- | --- | --- |
| `own-push-only` | `ownPushOnly` | `staleBecomesCurrent` | The evaluator posts only at a request's own push |
| `approval-only` | `approvalOnly` | `holdersReady` | Readiness by approval alone |
| `window-dequeues` | `dequeue` | `windowNeverDequeues` | A window step removes queued requests |
| `unread-as-none` | `unreadAsNone` | `entryRespectsCurrent` | An unread issue link is read as no issue |
| `ignore-conflicts` | `ignoreConflicts` | `holdersConflict` | A hold by any ready request of higher rank, conflict or not |
| `no-queue-hold` | `noQueueHold` | `queuedConflictNeverFree` | The rule before R25: a ready request whose head conflicts with a queued entry of equal or lower rank is freed |
| `shared-head-per-member` | `perMember` | `topReachesQueue` | The shared-head rule before R6's decision, the control that must deadlock |
| `top-layer-only` | `topLayerOnly` | `entryRespectsCurrent` | Judges only a stack's top layer (R8's mutant) |
| `no-stacks` | `noStacks` | `stackNeverHoldsItself` | Reads no stack at all, the control for the layers' noninteraction |
| `per-layer-rank` | `perLayerRank` | `holdersHigher` | The stack rule before the run-rank decision |
| `no-inheritance` | `noInheritance` | `topReachesQueue` | No rank inheritance from a ready upper stack layer |
| `same-stack-alias` | `sameStackAlias` | `stackNeverHoldsItself` | The shared-head rule before R7 version 19: a stack mate holds the shared head |
| `same-stack-alias-deadlock` (`same-stack-alias.patch`) | `sameStackAlias` | `topReachesQueue` | The same rule deadlocks the shared-layer stack |
| `no-cap` | `noCap` | `capRespected` | The rule before R26: no cap applies, so a request is freed while the queue is at its cap, outside a give-way |
| `cap-lowest-first` | `capLowestFirst` | `capByRank` | Free places go to the lowest effective rank first, so a lower-ranked request is freed while a higher-ranked one that every other rule frees waits without a place |
| `early-give-way` | `earlyGiveWay` | `giveWayOnlyPastReadGap` | The window gives way at the read bound, before the gap has passed: the timing control of the give-way witness |
| `base-conflict-ready` | `baseConflictReady` | `holdersReady` | Counts an unqueued head conflicting with the base as ready |
| `reconcile-dequeues` | `reconcileDequeue` | `windowNeverDequeues` | The reconcile removes queued requests in its final next-state record, which the shared monitor must see |
| `lower-rank-holds` | `lowerRankHolds` | `highestNeverHeld` | The evaluator names a ready, unqueued, directionally conflicting holder that does not rank above the subject, while it keeps the same-head and stack exclusions |
| `entry-collapses-race` | `approveAndEnter` | `noRaceInOneTransition` | Request 1's approval and request 2's entry on its now-stale passing post fall into one step, so the accepted race is no longer two steps long |
| `entry-never-queues` | `loseEntry` | `readyReachesQueue` | A fair entry still delivers its evaluator wakeup but loses GitHub's queue write and the queue append, so a continuously eligible request can stay outside forever |
| `never-release-holder` | `neverReleaseHolder` | `holderEventuallyReleased` | The evaluator refreshes a post's facts but keeps its previous conflict-hold verdict, so an unready blocker stays named after the post is current |

Each original fault names the property the model's spec gives it (R4 for the first six, and for the three of the queue cap and the read gap).
The root R4 list now has eleven semantic faults, including these two readiness faults; it is not a physical-patch count or a manifest-registration count.
A fault of a non-temporal property runs at `deep` on the original property, as at `24137c8d`: the simulator on `merge_window_full` and TLC on `merge_window_deep` at the depth's 300-second fault bound, with the observation matrix `24137c8d` gave `unread-as-none`, `ignore-conflicts` and `no-queue-hold`. At `ci` the same patch runs on the property's `<p>AtCi` alias, as `<fault>-at-ci`; `approval-only` and `window-dequeues` keep the `ci`-only registrations they had there, on `holdersReadyAtCi` and `windowNeverDequeuesAtCi`, and run at `deep` through their selector registrations below. A fault of a temporal property runs at both depths on its fast instance ("The fast check at `ci`").
The faults of the 24 holds with `induction` read the hold's induction row as their unpatched `exhaustive` baseline, and each still runs TLC from `init` and `step` on its patched tree ("Results from induction and from TLC").
Each of the three new faults violates its property on the old rule's own terms: `no-cap` is the rule before R26; `cap-lowest-first` and `early-give-way` change one comparison of the rule. `capFullTest`, `capByRankTest` and `giveWayAfterGapTest` failed on the evaluator before it applied the cap and the give-way ("Results at this revision").

The thirteen registered `code-*.patch` change the window's production code, not the model.
Each is a fault of the Go replay that must catch it, at both depths, and the runner runs it in `go-tests`, the replay again on a tree with the patch:

| Fault (patch) | Changes | Named property | What it breaks |
| --- | --- | --- | --- |
| `code-board-order-reversed` | `deliveryrank/rank.go` | `verdictAgreesWithTheModel` | Reverses board-byte order only in `Compare`. `boardOrderInProject` must report `kind=verdict reach=1 pr=4 head=4 model=held code=free`; no rank allowance permits reversing board order. |
| `code-creation-key-swapped` | `deliveryrank/rank.go` | `verdictAgreesWithTheModel` | Compares the issue key before creation time. `creationBeforeKey` must report `kind=verdict reach=1 pr=2 head=2 model=free code=held` for mutually conflicting requests at one project, priority and board place. |
| `code-approval-alone` | `mergewindow/ready.go` | `verdictAgreesWithTheModel` | In review mode, an approval makes a request ready without `Approval.Proof` or required checks. |
| `code-base-conflict-ready` | `mergewindow/ready.go` | `verdictAgreesWithTheModel` | Removing `approvalReadiness`'s `pr.Conflicting` refusal makes `baseConflictHolderCleared` hold #4 by #2 where the model and rank control free it. |
| `code-reconcile-returns-before-read` | `delivery/window_reconcile.go` | `windowSequenceAgreesWithTheModel` | The reconcile pass returns before it reads |
| `code-window-dequeues` | `mergewindow/evaluator.go` | `windowSequenceAgreesWithTheModel` | A window step dequeues each queued request |
| `code-stack-join-skipped` | `mergewindow/window.go` | `stackJoinAgreesWithTheModel` | `joinsStack` never joins a stack: at a shared head the code holds a request by a holder the model excludes as a stack mate |
| `code-tail-removes-building` | `mergewindow/tail.go` | `windowCapTailAndNeverReadAgreeWithTheModel` | The tail plan removes an entry that GitHub's group is already building |
| `code-tail-ignores-cap` | `mergewindow/tail.go` | `windowCapTailAndNeverReadAgreeWithTheModel` | The tail plan removes entries where no cap applies |
| `code-cap-not-applied` | `mergewindow/evaluator.go` | `windowCapTailAndNeverReadAgreeWithTheModel` | The evaluator's real snapshot skips `QueueCaps.Apply`, so a request is freed at a full queue |
| `code-never-read-no-give-way` | `mergewindow/evaluator.go` | `windowCapTailAndNeverReadAgreeWithTheModel` | The evaluator's pass skips `GiveWayUnreadSince`, so a head the window never read keeps its Not judged failures where the model gives way |
| `code-withhold-resolving-base-carry` | `mergewindow/evaluator.go` | `windowCarryAgreesWithTheModel` | `proveApprovals` requires `ForwardMergeOnly`, withholding carry that `BaseMergesOnly` permits across a conflict-resolving base merge |
| `code-carry-across-own-commit` | `mergewindow/conflicts/gitrepo.go` | `windowCarryAgreesWithTheModel` | `repository.forwardMergeOnly` treats a one-parent descendant commit as a base merge, so an approval carries across an own commit; non-ancestor approvals stay refused |

The manifest also plants each patch on the selector property of every original row that ran it ("Every original check and where it runs"):

| Fault | Patch | Named property | Original row |
| --- | --- | --- | --- |
| `own-push-only-deep` | `own-push-only` | `staleBecomesCurrentDeep` | `faults.txt:5` |
| `approval-only-deep` | `approval-only` | `holdersReadyDeep` | `faults.txt:1` |
| `window-dequeues-deep` | `window-dequeues` | `windowNeverDequeuesDeep` | `faults.txt:2` |
| `unread-as-none-deep` | `unread-as-none` | `entryRespectsCurrentDeep` | `faults.txt:3` |
| `ignore-conflicts-deep` | `ignore-conflicts` | `holdersConflictDeep` | `faults.txt:4` |
| `shared-head-per-member-deep` | `shared-head-per-member` | `topReachesQueueDeep` | `faults.txt:6` |
| `shared-head-per-member-within-three` | `shared-head-per-member` | `topReachesQueueWithinThree` | `shared-k3.txt:1` |
| `shared-head-per-member-within-four` | `shared-head-per-member` | `topReachesQueueWithinFour` | `shared-k4.txt:1` |
| `approval-only-inductive-step` | `approval-only` | `inductiveInvariantStep` | `ind-b-control.txt:1` |
| `no-inheritance-on-stacks` | `no-inheritance` | `topReachesQueueOnStacks` | `stack-native.txt:3` |
| `same-stack-alias-on-stacks` | `same-stack-alias` | `stackNeverHoldsItselfOnStacks` | `stack-native.txt:4` |
| `same-stack-alias-deadlock-on-stacks` | `same-stack-alias` | `topReachesQueueOnStacks` | `stack-native.txt:5` |
| `per-layer-rank-on-stacks` | `per-layer-rank` | `holdersHigherOnStacks` | `stack-native.txt:6` |
| `no-stacks-on-stacks` | `no-stacks` | `stackNeverHoldsItselfOnStacks` | `stack-native.txt:7` |
| `top-layer-only-on-stacks` | `top-layer-only` | `entryRespectsCurrentOnStacks` | `stack-native.txt:8` |
| `shared-head-per-member-at-deep`, `no-inheritance-at-deep`, `same-stack-alias-deadlock-at-deep` | `shared-head-per-member`, `no-inheritance`, `same-stack-alias` | `topReachesQueueDeep` | none: the run `24137c8d` gave `shared-head-per-member` (with its matrix), `no-inheritance` and `same-stack-alias-deadlock` on `topReachesQueue` at `deep`, TLC on `merge_window_deep` at 300 s |
| `<fault>-on-fixtures`, for the seven remaining faults of the observation matrix | that fault's | `<p>OnFixtures` of the property the fault names | none: the original fault's run on the fixtures, with its matrix |
| `no-cap-on-cap-gap`, `cap-lowest-first-on-cap-gap`, `early-give-way-on-cap-gap` | `no-cap`, `cap-lowest-first`, `early-give-way` | `capRespectedOnCapGap`, `capByRankOnCapGap`, `giveWayOnlyPastReadGapOnCapGap` | none: new rows, TLC on the four fixtures of the queue cap and the read gap (`capGapInit`) |
| `reconcile-dequeues-deep`, `lower-rank-holds-deep`, `entry-collapses-race-deep` | `reconcile-dequeues`, `lower-rank-holds`, `entry-collapses-race` | `windowNeverDequeuesDeep`, `highestNeverHeldDeep`, `noRaceInOneTransitionDeep` | none: new rows, TLC on `merge_window_deep` at the 180-second, 140-second and 180-second fault bounds |
| `entry-never-queues-deep`, `never-release-holder-deep` | `entry-never-queues`, `never-release-holder` | `readyReachesQueueDeep`, `holderEventuallyReleasedDeep` | none: new rows, TLC on the full deep instance at the 4,820-second bound |
| `reconcile-dequeues-on-fixtures`, `lower-rank-holds-on-fixtures`, `entry-collapses-race-on-fixtures`, `entry-never-queues-on-fixtures`, `never-release-holder-on-fixtures` | `reconcile-dequeues`, `lower-rank-holds`, `entry-collapses-race`, `entry-never-queues`, `never-release-holder` | `windowNeverDequeuesOnFixtures`, `highestNeverHeldOnFixtures`, `noRaceInOneTransitionOnFixtures`, `readyReachesQueueOnFixtures`, `holderEventuallyReleasedOnFixtures` | none: new rows on the fifteen fixtures at `deep` with 1,800 seconds, three of them with observations |
| `reconcile-dequeues`, `lower-rank-holds-at-ci`, `entry-collapses-race-at-ci` | `reconcile-dequeues`, `lower-rank-holds`, `entry-collapses-race` | `windowNeverDequeuesAtCi`, `highestNeverHeldAtCi`, `noRaceInOneTransitionAtCi` | none: new `ci` rows, simulator on the fixtures |
| `entry-never-queues`, `never-release-holder` | `entry-never-queues`, `never-release-holder` | `readyReachesQueue`, `holderEventuallyReleased` | none: new `ci` and `deep` rows, TLC on `merge_window_fast_holder` |

The `ci` registrations of the same patches, each on the `<p>AtCi` alias of the property it names, with no `checks`: `unread-as-none-at-ci`, `ignore-conflicts-at-ci`, `no-queue-hold-at-ci`, `top-layer-only-at-ci`, `no-stacks-at-ci`, `per-layer-rank-at-ci`, `same-stack-alias-at-ci`, `no-cap-at-ci`, `cap-lowest-first-at-ci` and `early-give-way-at-ci` ("The fast check at `ci`").

A fault may also violate a property that follows from the same fault.
For each of the seven remaining original faults that the historical observation matrix names, its `<fault>-on-fixtures` fault carries that matrix as its `checks`, including `no-queue-hold` → `entryRespectsCurrent` with its cause ("Fault co-violations: the complete historical observation matrix"). The four remaining original faults that ran at `deep` with a matrix at `24137c8d` carry it there again, with its causes: `unread-as-none`, `ignore-conflicts`, `no-queue-hold` and `shared-head-per-member` (through `shared-head-per-member-at-deep`).
The three faults of the queue cap and the read gap carry one permitted co-violation each at `deep`, a simulate observation of `entryRespectsCurrent` with its cause: each frees a request that the sound verdict of the current facts holds or makes wait, so that request's entry breaks the sticky comparison. Each was shown on a copy of the model with that fault's patch applied, by a case that steps to the entry with the patched `evaluate` and fails on the sound model (2026-12-06). `no-cap` does not violate `capByRank` as the architect decided it: with no cap applied no request waits for the cap, so no order is broken, and `capRespected` is the property it violates.
`ignore-conflicts` and `ignore-conflicts-on-fixtures` permit one co-violation as well, in the simulate observation of `entryRespectsCurrent` that their matrix already held, with the cause of `cap-lowest-first`'s. The fault makes every pair of heads conflict, so a ready request that the sound rule frees is held, and its place under the cap goes to a request lower in the cap's order, which posts Free and current and enters; `enter` sets `badEntry` because the sound verdict of the current facts makes that request wait for the cap. The matrix of `24137c8d` predates the cap, and the simulator found this violation at `a2af879c`, `71f4370f` and `0796ad3f`. The fault is still caught on `holdersConflict`, the property it names, and its other observations, `holdersHigher` among them, must still hold.
The `base-conflict-ready` fault has a fast `holdersReadyAtCi` invocation, a full-environment `holdersReadyDeep` invocation, and an on-fixtures invocation with additional observations.
Its closed observation universe is `highestNeverHeld`, `windowNeverDequeues` and `noRaceInOneTransition`, each simulated on `merge_window_full` at deep bounds.
Only `highestNeverHeld` permits a co-violation: an approved request falsely made ready can hold the highest-ranked sound-ready request.
`baseConflictFaultCoViolationTest` observes that cause through `evaluateWith`.
The other two observations must hold; no new temporal observation or induction row is claimed.
Every existing co-violation reason is unchanged, and so are the original observation matrices, but for the co-violation of `entryRespectsCurrent` that `ignore-conflicts` now permits.
An exhaustive observation of an original temporal property names that property's fixture alias, `<p>OnFixtures`, whose start holds the remaining fixtures and those of the queue cap and the read gap; one of a scenario names the scenario's alias as before. A simulate observation names the original property, which the `deep` depth samples on `merge_window_full`, as the matrix's "simulator" column did.
A must-hold observation that the patched model violates fails the run, and a permitted co-violation that stays clean is reported as not observed.
Eighteen registrations carry at least one permitted co-violation: the sixteen earlier ones, `lower-rank-holds-on-fixtures` and `never-release-holder-on-fixtures`. `entry-never-queues-on-fixtures` carries one must-hold observation (`staleBecomesCurrent`) and no permitted co-violation. The other 67 registrations carry no `checks`, so each checks only the property it names.

### Definition controls

Each model control in `controls/` changes one definition of `merge_window.qnt`, never a test or the planted faults' `evaluate` call.
The two current production controls are applied separately, each alone to an isolated copy of the tree.

- `controls/one-rank-restored-dependency-gap.patch` changes only `compareEffective` from `Ranked.Effective` to `Ranked.Own`.
  `CompareRank` remains canonical.
  The complete verdict comparison must report a real `blockedByRaised` disagreement for `pr=4 head=4 model=free code=held`, with no known-failure allowance.

- `controls/one-rank-restored-old-comparator.patch` changes only `mergewindow/rank.go`.
  `CompareRank` compares lower numeric priority first, treating `nil` as `math.MaxInt`, then returns equal for different projects at equal priority.
  Within one project at equal priority, it compares `Ranked.Own` through the unchanged `deliveryrank.Compare`: board rank, then creation time, then key.
  `compareEffective` calls that same comparator, so holds also ignore inherited effective rank.
  Priority-first ordering must make `boardBeforePriority` disagree, cross-project equality must make `crossProjectRankGap` disagree, and own-rank holds must make `blockedByRaised` disagree.

Both controls preserve the no-issue ordering and leave unread-rank handling, tests, probes, model rules and inputs unchanged.
The old-comparator control's priority and project comparisons cannot distinguish the probe's equal-priority, same-project facts.
Its canonical own-rank tiebreak must therefore keep `rankProbe` strict in both directions, with every known-failure allowance closed.
The separate `faults/code-creation-key-swapped.patch` keeps its native coverage; neither manual control replaces or changes it.
These are manual definition-control procedures, not native parts or steps.

Before BaselineB, export `LEGION_TEST_MODEL_TRACE_CACHE` as one owned absolute directory.
Use that same directory for BaselineB, the dependency-gap comparison and all three separate full old-comparator runs.
The existing wrapper caches only Quint trace generation there, never test results or comparisons.
Every patched comparison remains a fresh full run.

First require one complete passing unpatched comparison, BaselineB, through `python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestVerdictAgreesWithTheModel 0`.
For each patched comparison, use the existing wrapper's `go violation` mode with the same Bazel target, complete test selection and source bound.
Point `MODEL_BASELINES` at that same BaselineB and keep `MODEL_RUN`, `MODEL_COMMIT` and `MODEL_ROW` identical to the baseline's identity.
The complete comparison retains every scripted scenario, the saved race, the existing sample and all coverage minimums.
Run the dependency-gap control's complete comparison separately with its required disagreement above.

For the old-comparator control, run three separate full patched comparisons on three fresh candidate copies.
Each full run must report real verdict disagreements in `boardBeforePriority`, `crossProjectRankGap` and `blockedByRaised`.
Use one exact structured verdict matcher per run, respectively for those three scenarios, with the corresponding `test`, `kind`, `reach`, `pr`, `head`, `model` and `code` fields.
Do not filter the test by scenario, combine the three runs or reuse a cached test result.
Require the canonical creation/key probe results and zero comparisons counted or allowed as known rank failures in every patched run.
A build failure, setup error, panic, timeout, different assertion failure or missing complete passing baseline detects neither control.

The rows below preserve the historical measurements, not results on version 41. Those runs applied each control on a patched copy, then ran `go -C tools run ./models/cmd/models run merge-window --depth ci --stage test --jobs 1`.
The named test must fail, and the unpatched test stage must pass.
The first eleven controls were first measured at `bce832156ee`, when the module had 23 cases, through `quint test --match`.
Five further controls cover the `blocked_by` rule and the required checks.
Most rows below measured all 80 cases at 10,000 samples and seed 6540 on 2026-12-05. Changed controls identify which historical mutation their result measured.

| Control (patch) | Definition it changes | Test that must fail | Result at this revision |
| --- | --- | --- | --- |
| Two projects' issues of one priority rank equal (`cross-project-rank`) | `compareRankIn`: makes those issues equal even though board rank is one order across projects | `rankTest`, `rankOneBoardOrderAcrossProjectsTest` | Historical v37 mutation: 10 of 122 cases failed at 10 samples, seed 6540, in 61.0 s. Version 41 moves its context to the single rule; the old priority-setting tests are retired. |
| An approval at any head is ready (`approval-at-any-head`) | `readiness` | `readinessTest`, `verdictTest` | `test` FAIL: both fail, with 28 of 80 cases; 94.4 s |
| Required checks ignored (`failed-check-ignored`) | `readiness`: returns ready after checks are read, regardless of their results | `readinessTest`, `requiredCheckRunningOrMissingTest` | Historical failed-check mutation: `readinessTest` failed, with 2 of 80 cases; 171.8 s. Version 41 also distinguishes running and missing results. |
| Queued readiness ignored (`queued-readiness-ignored`) | `readiness` | `readinessTest` | `test` FAIL: `readinessTest` fails, with 9 of 80 cases; 158.1 s |
| Unread checks count with no approval at the head (`unread-checks-without-approval`) | `readiness` | `unreadTest`, `readinessTest` | `test` FAIL: both fail, and no other case; 275.6 s |
| Checks at an older head accepted (`older-checks-pass`) | `readiness`: reads only `checksHead == 0` as no checks fact, and reads checks of another head as if read at the head, so the older head's passes count at the new head and make the pull request ready | `readinessTest`, `requiredCheckRunningOrMissingTest`, `pushedHeadWaitsForItsChecksTest`, `pushedHeadUnreadChecksNotJudgedTest` | `quint test merge_window_test.qnt` on a patched copy (2026-12-06, the four named cases by `--match`, 10 samples, seed 6540): all four fail at `QNT508`; 17.7 s. The rest of the file was not run under this control. |
| A lost event is recorded anyway (`lost-event-recorded`) | `record` | `lostEventNeedsReconcileTest` | `test` FAIL: `lostEventNeedsReconcileTest` fails, with 4 of 80 cases; 187.9 s |
| A failed conflict answer is never asked again (`failed-conflict-never-asked-again`) | `evaluationFacts`, the conflict answers a pass asks again | `failedConflictReadTest` | `quint test` FAIL on a patched copy (2026-12-06, all 122 cases at 10 samples, seed 6540): `failedConflictReadTest` fails, and no other case; 76.6 s |
| `MERGE_LIMIT = 3` (`merge-limit-three`) | `MERGE_LIMIT` | `mergeLimitTest` | `test` FAIL: `mergeLimitTest` fails, and no other case; 163.0 s. At the revision before the review's fixes (2,000 samples, 106 cases): the same, 89.9 s |
| The catalog lets a commit conflict with itself (`catalog-self-conflict`) | `CATALOG` | `catalogHasNoSelfConflictTest` | `test` FAIL: `catalogHasNoSelfConflictTest` fails, and no other case; 192.4 s |
| The shared-head rule before the decision (`shared-head-per-member-rule`) | `evaluateHeadFrom` (`evaluateHeadIn` before the evaluator judged each request once), the verdict a shared head gives | `sharedHeadTopEntersTest`, `sharedHeadTest` | `test` FAIL: both fail, with 6 of 80 cases; 156.9 s. At the revision before the review's fixes (2,000 samples, 106 cases): both fail, with `sharedHeadLayerTest`, `sharedHeadLayerOldRuleDeadlocksTest`, `sharedHeadLayerAliasReadsOnlyCurrentStacksTest` and `queuedAliasAtAConflictingHeadTest`, 6 of 106 cases; 97.0 s |
| A holder must outrank every tied top (`holders-higher-forall`) | `holderHigherIn`: changes only the outer `exists` over `judgedFor` to `forall` | `merge_window_five_test::tiedTopsWithDifferentRunRanksTest` | `quint test` FAIL with `QNT508` on a patched copy (2026-12-09, `merge_window_five_test`, 2,000 samples, seed 6540, 18 s); the unpatched run passes all 2,000 samples (35 s) |
| An unfinished prerequisite lends no rank (`no-direct-blocking`) | `blockedByLendersOf`: names no request whose issue the prerequisite blocks | `blockedByRaisesThePrerequisiteTest` | `quint test` FAIL on a patched copy at `2a7dfcc3` (2026-12-08, the named case by `--match`, 10 samples, seed 6540): fails at its first assertion, that 4 takes 1's rank (`merge_window_test.qnt` line 149); the unpatched case passes |
| A prerequisite takes only the ranks of the issues it blocks directly (`one-hop-blocking`) | `effectiveRanksWith`: one step of lending, not its closure | `blockedByTransitiveTest` | `quint test` FAIL on a patched copy at `2a7dfcc3` (as above): fails at its first assertion, that 3 takes 1's rank through 4 (line 169); the unpatched case passes |
| A finished prerequisite still takes ranks (`finished-blocking`) | `blockedByLendersOf`: no longer checks the prerequisite's `finished`; the dependent must still be unfinished | `blockedByRaisesThePrerequisiteTest` | `quint test` FAIL on a patched copy at `2a7dfcc3` (as above): fails at the assertion that a finished 4 keeps its own rank (line 152); the unpatched case passes |
| A running required check counts as passed (`running-check-ready`) | `checksPassed` | `requiredCheckRunningOrMissingTest` | `quint test` FAIL on a patched copy at `2a7dfcc3` (as above): fails at the assertion that a running `ci-ok` leaves the pull request not ready (line 219); the unpatched case passes |
| A missing required check counts as passed (`missing-check-ready`) | `checksPassed` | `requiredCheckRunningOrMissingTest` | `quint test` FAIL on a patched copy at `2a7dfcc3` (as above): fails at the assertion that a missing `ci-ok` leaves the pull request not ready (line 220); the unpatched case passes |
| Cap entry by effective rank alone (`cap-effective-rank-only`) | `capBefore`: drops the own rank after the effective rank, so heads of one effective rank go by number | `capInheritedTieByOwnRankTest`, `capInheritedTieByOwnCreationTest`, `capInheritedTieBeforeStackTest`, `capInheritedTieAtSharedHeadTest`, `capInheritedTieByRankPropertyTest`, `capInheritedTieRankControlTest` | `quint test` FAIL on a patched copy (2026-12-08, the `capInheritedTie` cases by `--match='^capInheritedTie.*Test$'`, 2,000 samples, seed 6540): the six named cases fail, each at its first assertion of the place, and `capInheritedTieHoldsNothingTest`, the guard that one effective rank holds nothing, passes; all seven pass unpatched |
| The base's `CompareRank` breaks board-rank ties by creation time, then key (`one-rank-tie-break`) | `CompareRank` (`mergewindow/rank.go`), with `CreatedAt` added to `DeliveryRank` and `IssueFacts` (`model.go`, `snapshot.go`): at one priority in one project, board rank, then creation time, then key; priority first and the cross-project tie stay | `TestVerdictAgreesWithTheModel` (Go) | `go test -count=1 -run '^TestVerdictAgreesWithTheModel$'` FAIL on a patched copy of the tree (2026-12-07): the probe found the one rank ("CompareRank ranks the one created first above one with an earlier key: true, and of two created at one time the earlier key above: true"), 0 comparisons counted as known failures, 164 of 850 differ, among them each former known failure, e.g. "state 0 (init): head 3: #3: the model says held, held by [2] ...; the code gives the rank control's answer, a known failure of the rank (two issues at one board place ranked equal) on the old rank, and a failure on this base" |

Each historical patched run exited 1. For version 41, every control receives a fresh `git apply --check`; stale context in `merge-limit-three` is moved to the current comment while preserving its mutation from `MERGE_LIMIT = 2` to `3`.
The five controls of the `blocked_by` rule and the required checks ran on 2026-12-08 on patched copies of `tests/models` at `2a7dfcc3` and again at `ded1fd31`, each through `quint test merge_window_test.qnt --main=merge_window_test --backend=rust --seed=6540 --max-samples=10 --match='^<the named case>$'`. Each exited 1 with one `Error [QNT508]: Assertion failed` at the line its row names (lines 149, 169, 152, 219 and 220 at both heads). The three named cases passed unpatched in the same way at both. The patches were first run on 2026-12-07 at `5eee445a`, where the same assertions stood at lines 114, 134, 117, 184 and 185; later commits moved them.
The `cap-effective-rank-only` control ran the same way on 2026-12-08 at 2,000 samples. Before `capBefore` read own ranks, the same command on the unchanged `merge_window.qnt` failed the four cases written first (`capInheritedTieByOwnRankTest`, `capInheritedTieByOwnCreationTest`, `capInheritedTieBeforeStackTest`, `capInheritedTieAtSharedHeadTest`), each at its first assertion of the place, and passed `capInheritedTieHoldsNothingTest`.
The historical counts cover `merge_window_test.qnt` only. The test stage also runs `merge_window_fast_test.qnt`, which can reject a control that changes a computed start without changing its literal.
The readiness schema changes only the targets/context of `approval-at-any-head`, `unread-checks-without-approval` and `queued-readiness-ignored`.
Their mutations remain approval at any head, unread checks without a standing approval, and no queued-readiness exception, respectively; the intended tests and every bound remain unchanged.
Checks read only at an older head make `readiness`'s checks row `p.checksHead != p.head or p.unread.contains("checks")`. This changes only the context of `approval-at-any-head`, `failed-check-ignored` and `unread-checks-without-approval`, whose mutations stay. `older-checks-pass` reads only `checksHead == 0` as no checks fact and reads checks of another head as if read at the head (`checksPassed({ ...p, checksHead: p.head })`), so the older head's passes count at the new head and make the pull request ready.
The `ci` depth now runs the `test` stage at 2,000 samples. Each test a control must fail is one case of fixed states, run once, so the sample count does not decide it.
For the queue cap and the read gap, the context lines of `merge-limit-three` (the comment after `MERGE_LIMIT`) and `shared-head-per-member-rule` (the line after `val shared`, which now chooses the members of a repository that cannot be judged as a whole) changed; each patch still changes the one definition it changed. Both ran again on 2026-12-06, each on a patched copy of the revision before the fixes of the review of `dd481897` through `run merge-window --depth ci --stage test --jobs 1`, and each run exited 1 with the named tests failing; those fixes touch neither definition, and no control ran again after them.
The value-binding rewrites moved the context of `one-hop-blocking` (the line after the `sources` fold now binds the ranks to a `val`) and of `shared-head-per-member-rule` (the `tops` test now compares with `Set()`, and `headHolders` reads `PRS` by membership). Each patch still replaces the same lines of the one definition it changed with the same new text: the `sources` fold with one step of lending, and the `shared` choice with `own`.
The cycle-aware definitions refresh only the context of `no-direct-blocking`, `one-hop-blocking`, `finished-blocking` and `shared-head-per-member-rule`, and retain their original mutations.
The `cap-effective-rank-only` control still removes only the own-rank tie-break; it keeps the unread-effective-rank guard.
No current patched result or applicability check is claimed here.

At version 37 two controls ran again on 2026-12-06 through `quint test` (all cases, 10 samples, seed 6540) on a copied model directory. `cross-project-rank` was inverted to make two projects' issues of one priority equal, matching c-rule's negative control: "The quint tests of the model fail when rank compares two projects' issues of one priority as equal". Version 41 keeps that mutation in the single board-order comparator. `failed-conflict-never-asked-again` still changes the expression moved from `evaluateWith` to `evaluationFacts`. Those historical runs do not measure the version 41 controls.

The `holders-higher-forall` control belongs to this definition-control table, not the planted-fault schedule.
It changes no evaluator call or test.
Run `merge_window_five_test` explicitly on a patched copy with the `ci` command in [native-checks.md](native-checks.md#check-merge-window-ci-test-merge-window-test-qnt-id4116665f-five-request-tests).

## Results at this revision

The results below ran on the archived runner, before the checker-native steps replaced it.
Its legs (`tests`, `simulate`, `exhaustive`, `go`), `--enforce-limit` and its `go -C tools run ./models/cmd/models` commands are recorded as they ran, and are no current command.
The current commands are the native steps of [native-checks.md](native-checks.md), and their results are the `model-merge-window` legs' check runs.
The measured results name their source commits below. They do not establish a result for later source corrections.
No passing proof or native-fast deadline result is inferred from an archived run.

### Results measured at `ded1fd31`

The measurements below are archived from `ded1fd31` (2026-12-08), not from the current model or production code.
After that measured head, `41f487bc` added `carryproof.go` and changed `Evaluator.carry`, and `15d3ec27` changed `subject` in `merge_window.qnt` to include unread reviews.
Those changes have no replacement results recorded in this section; the numbers below remain measurements of the named heads.
`f0994ab6` added the carry replay, and `ded1fd31` changed Go test helpers, the input name of the harness's dequeue mutation (GitHub's `dequeuePullRequest` takes `id`), README text and BUILD comments.

**The `tests`, `simulate` and `exhaustive` legs** ran in build Jobs (amd64, 4 CPUs, 16 GiB, `--jobs 4`, Quint 0.35.0, Rust evaluator 0.8.0, Apalache 0.62.4) at `ded1fd31`, first without and then with `--enforce-limit`:

| Leg | Job | Without the limit | With the limit | Result |
| --- | --- | --- | --- | --- |
| `tests` | `model-mw-i8-tests-g4vns` | 255.0 s | 258.6 s | both exit 0: two typechecks and the three test files (the files declare 141, 4 and 9 cases) at 2,000 samples, seed 6540 |
| `simulate` | `model-mw-i8-simulate-hlgz4` | 196.7 s | 203.8 s | both exit 0: every hold, violate and witness, and every fault of a model property that the simulator decides, with no FAIL, NORESULT or NOTRUN |
| `exhaustive` | `model-mw-i8-exhaustive-tdd92` | 302.1 s, over the limit | 269.5 s | both exit 0: the 9 temporal properties and the 6 temporal faults decided; the Apalache server served 8 transpiles |

The two temporal faults added for the holds that had none were caught at 26 and 53 distinct states: `entry-never-queues` violates `readyReachesQueue`, `never-release-holder` violates `holderEventuallyReleased`, each on `merge_window_fast_holder` with its weak fairness unchanged (at `e956dc23`, 65.8 s and 57.6 s, most of it the transpile).
The build Jobs vary between runs by about 10%: the same `exhaustive` leg took 274.0 s and 271.4 s at `e956dc23`, and 302.1 s and 269.5 s here. The first run of the `exhaustive` leg took 302.1 s, over the 5-minute limit, and exited 0; the run with the limit took 269.5 s. The `go` leg is further over the limit than any other.

**The CI runner** (GitHub's `ubuntu-24.04-arm`, 4 vCPU) ran the pull request's legs on the run for head `f0994ab6` (GitHub's merge ref of that head with its base) with `--enforce-limit`: `tests` 140.8 s, `simulate` 97.7 s and `exhaustive` 153.2 s, each with every selected check passing.
Its `go` leg took 301.4 s and reached the limit. The sequence replay (267.2 s), the captured trace (212.4 s) and the stack-join replay (35.5 s) passed; the verdict replay (build 164.0 s, run 129.3 s), the sampler coverage, the cap-tail replay, the carry replay and all eleven code faults gave NORESULT, `reached the ci limit of 5m`. No row failed. The cause was the archived runner's compile duplication: its `run` built one `-trimpath` test binary for each named Go test, four at once on 4 vCPUs, so each of the first four builds took 164 s. This is NORESULT, never a pass; the native route now runs each comparison as its own Bazel test of the one `go_test_part` target, in a leg of its own.

**The Go replays with PostgreSQL, run serially** (`--jobs 1`, so the test binaries compile one after another; a build Job with PostgreSQL 17 and pgvector, `model-mw-i10-gopg1-pdlwf`, at `ded1fd31`, without `--enforce-limit`): exit 0 after 805.2 s of wall time, 2.7 times the 5-minute limit.
All seven replays passed at that measured head: the verdict replay in 236.5 s (build 56.4 s, run 180.0 s), the sequence replay in 67.4 s, the captured trace in 23.9 s, the sampler coverage in 47.1 s, the stack join in 2.6 s, the cap-tail replay in 76.2 s and the carry replay in 83.5 s.
Each of the eleven code faults was caught by its replay (`caught: Go tests failed: ...`), and the replay of each passed unpatched first.
This is the one complete recorded result of the `go` leg's rows at `ded1fd31`; with the compile duplication gone the rows still needed 13 minutes in that class.

**The 17 definition controls of the model, on the whole `merge_window_test.qnt`** (`quint test --main=merge_window_test --backend=rust --seed=6540 --max-samples=10`, a patched copy for each, at `ded1fd31`, the pod, 1,926 s in all, the eighteenth patch included in the run): each of the 17 definition controls of the model exited 1, and the unpatched file passes all 141 cases. The first cases each control failed:

| Control | Cases that failed (the first of them) |
| --- | --- |
| `approval-at-any-head` | `pushedHeadUnreadChecksNotJudgedTest`, `readinessTest`, `baseConflictQueuedTest`; the current carry case `ownCommitClearsCarryTest` awaits execution |
| `cap-effective-rank-only` | the six `capInheritedTie*` cases |
| `catalog-self-conflict` | `catalogHasNoSelfConflictTest` |
| `cross-project-rank` | `rankTest`, `rankOneBoardOrderAcrossProjectsTest`, `rankNoIssueLowestTest`, `rankTieByCreationTest` |
| `failed-check-ignored` | `requiredCheckRunningOrMissingTest`, `pushedHeadWaitsForItsChecksTest`, `checkResultEventTest`, `readinessTest` |
| `failed-conflict-never-asked-again` | `failedConflictReadTest` |
| `finished-blocking` | `blockedByRaisesThePrerequisiteTest`, `blockedByTransitiveTest` |
| `lost-event-recorded` | `baseConflictLostObservationTest`, `resolvingMergeLostObservationTest`, `lostEventNeedsReconcileTest` |
| `merge-limit-three` | `mergeLimitTest` |
| `missing-check-ready` | `requiredCheckRunningOrMissingTest` |
| `no-direct-blocking` | `blockedByRaisesThePrerequisiteTest`, `blockedByTransitiveTest`, `blockedByUnreadTest` |
| `older-checks-pass` | `requiredCheckRunningOrMissingTest`, `pushedHeadWaitsForItsChecksTest`, `readinessTest` |
| `one-hop-blocking` | `blockedByTransitiveTest`, `capInheritedTieBeforeStackTest` |
| `queued-readiness-ignored` | `requiredCheckRunningOrMissingTest`, `readinessTest`, `baseConflictQueuedTest` |
| `running-check-ready` | `requiredCheckRunningOrMissingTest`, `pushedHeadWaitsForItsChecksTest`, `checkResultEventTest` |
| `shared-head-per-member-rule` | `sharedHeadTest`, `sharedHeadTopEntersTest`, `sharedHeadLayerTest` |
| `unread-checks-without-approval` | `readinessTest`, `unreadTest` |

The eighteenth control, `one-rank-tie-break`, patches the window's production code, so `quint test` passes under it (exit 0); the Go replays' allowance holds it ("Definition controls"), and it was not run again at `ded1fd31`.

**Checks of the pod** (2 CPUs, PostgreSQL), at `ded1fd31`:

- `go -C packages/envoy test -count=1 -v -run '^TestVerdictAgreesWithTheModel$' ./internal/dispatch/mergewindow/` printed `--- PASS: TestVerdictAgreesWithTheModel (276.16s)` and exited 0. It compared 2,077 states and 7,544 head verdicts: 15,141 comparisons, of which 13,256 agree with the model and 1,885 are known rank failures that no agreement count holds (70 two projects' issues of one priority, 39 priority before board rank, 1,756 one board place, 20 `blocked_by`), and 0 differ otherwise. The admission list compared 7,544 heads: 6,620 agree and 924 are known rank failures. The test reports `full conformance: FAIL` while those remain. The allowance closes when the base's `CompareRank` adopts the one board order.
- `go -C packages/envoy test -count=1 -v -run '^(TestWindowSequenceAgreesWithTheModel|TestCapturedTraceIsAcceptedByTheModel)$' ./internal/dispatch/mergewindow/...` printed both `--- PASS` lines (the captured trace in 61.61 s, the sequence replay in 100.97 s) and exited 0. The sequence replay compared 1,320 verdicts: 1,108 agree, 212 are known rank failures, 0 differ otherwise.
- The cap-tail replay compared 19 traces, 366 states and 347 steps, and the carry replay 12 subtests, 135 states and 123 steps with 516 agreeing verdict comparisons, no known-rank allowance and no unexpected difference.
- Each of the five code faults added with the two real-effect replays failed its replay at the first difference its row in "Planted faults" names, in an isolated patched tree of `f0994ab6` with `ded1fd31`'s test files (the production code was the same in both); each unpatched replay passed.
- `git apply --check -p1` of all 52 patches of `faults/` and `controls/` (34 and 18) exited 0 for each.
- The five definition controls of the `blocked_by` rule and the required checks failed their named cases at lines 149, 169, 152, 219 and 220, and the three named cases passed unpatched ("Definition controls").

**Not run to a result at `ded1fd31`:** the deep rows.
The full-environment proofs (`holds:merge_window_deep`, the induction rows) stay NORESULT as their rows state.
At the time of that record, two deep rows of the fixtures, `holderEventuallyReleasedOnFixtures` and `readyReachesQueueOnFixtures`, which carry the two new temporal faults at fixture size, were running as build Jobs at `f0994ab6`; no result is recorded here.
The safety holds' on-fixtures faults waited for the `holds:merge_window_checks` row, whose archived need is 354,190 s and a checkpoint bucket.

### Corrections of the inductive invariants

The regressions of `merge_window_deep_test.qnt` used Quint 0.35.0, Rust evaluator 0.8.0 and seed 6540 (`0x198c`), in a development pod (2 CPUs) on 2026-12-07:

```sh
quint test merge_window_deep_test.qnt --main=merge_window_deep_test --backend=rust --seed=6540 --max-samples=2000 --verbosity=3
```

Against the candidates of `5eee445a`, before the corrections, the command exited 1 with six `Error [QNT508]: Assertion failed`, one in each case that a correction must change.
`strengthenedRefusesReadAgesApartTest` and `holdersSoundRefusesReadAgesApartTest` failed: both candidates admitted actual read age 0 with recorded age 2.
`unreadReviewsPostIsSoundTest` and `unreadChecksPostIsSoundTest` failed at `verdictSound`, after their assertions that head 2's post is current and names the unread fact had passed.
`strengthenedRefusesAnEarlyRaceTest` failed on a race at counter 0, and `strengthenedRefusesAnotherStateAtCounterZeroTest` on a state after a read gap at counter 0.
The three controls passed: a read gap from those ages leaves `READ_AGES`; both candidates keep the start, two read gaps and the reconcile after them; and `strengthened` keeps a race at counters 2 and 3.
After the corrections the same command exited 0, all nine cases passing.

Both changed Quint files typechecked, `validate` passed, `reads` printed the committed `../reads.txt`, and every fault and control patch passed `git apply --check`.
`go -C tools run ./models/cmd/models run merge-window --depth ci --leg tests --jobs 1` passed the three test files at 2,000 samples, seed 6540, in 206.9 s; `merge_window_deep_test.qnt` took 15.3 s of it.
Two literal-start generator runs wrote the committed file byte for byte.
These results evaluate the predicates on concrete states. No Apalache start, step or implication row ran for this change, so no induction result is claimed.

### Holder properties for a member that keeps its own verdict (R8)

The regression used Quint 0.35.0, Rust evaluator 0.8.0 and seed 6540 (`0x198c`), before and after the `judgedFor` correction:

```sh
quint test merge_window_test.qnt --main=merge_window_test --backend=rust --seed=6540 --max-samples=2000 --match='^unreadMemberJudgedAtOwnRankTest$'
```

Before the correction, the test exited 1 with `Error [QNT508]: Assertion failed` at `inspect(and { holdersHigher, holdersConflict, stackNeverHoldsItself })`, after the conditional held/queued-state assertion.
Its seed line was `Use --seed=0x198c --match=unreadMemberJudgedAtOwnRankTest to repeat.`
After the correction, the same command exited 0: `ok unreadMemberJudgedAtOwnRankTest passed 2000 test(s)`.
Both changed Quint files typechecked, the two literal-start generator runs were byte-identical to each other and the committed file, manifest validation passed, `reads` matched the committed file, and the 33 patches of that run's loop passed `git apply --check`.
The directory held 40 patches then (22 fault patches and 18 controls), so the loop did not cover every one; the archived loop in "Results measured at `ded1fd31`" covered every patch.
`go -C tools run ./models/cmd/models run merge-window --depth ci --leg tests --jobs 1` passed both test files at 2,000 samples, seed 6540.
The three sound-model simulations and the two `ignore-conflicts` simulations at 50,000 samples of 30 steps were deferred to a builds Job; no result for those full-bound runs is claimed here.

### Root spec v41: rank and readiness

The local rank/readiness checks use Quint 0.35.0, Rust evaluator 0.8.0, seed 6540 and the existing bounds. All thirteen Quint files typechecked; the sequence-scenario file typechecked again after its entry-boundary regression was added. Two literal-start generator runs produced identical bytes, and all four equality cases passed. The local `tests` leg passed both test files: 133 `run` cases in `merge_window_test.qnt` at `1e2e9fca` (141 at `f0994ab6`) and four literal-start cases. It used `--jobs 1` to keep one Quint command running at a time; this is not a measurement of CI concurrency or its runtime.

The six named decoder/saved-race/sampler/sequence/captured-trace Go tests passed. The focused rank regressions and `TestSequenceEntryRankFailuresStaySeparate` passed too. The sequence replay completed 368 states and 344 steps: 1,348 verdict comparisons, 1,301 agreements, 47 known rank failures (2 cross-project ties, 45 priority-before-board, 0 `blocked_by`) and no other difference. It separately counted three entry continuations after matching priority-before-board check refusals, with no agreement credit. Those queue events are trace-directed external inputs, not evidence of successful real admissions.

The verdict replay exited 1 only on readiness-producer refusals: 1,666 states and 6,051 head verdicts compared, 12,153 verdict comparisons, 12,070 agreements, 83 known rank failures (7 cross-project ties, 27 priority-before-board, 49 `blocked_by`) and no other difference. Its 22 refused states comprise five running/missing/current-head-check cases, fourteen base conflicts and three approvals behind a conflict-resolving merge. The admission list compared 6,051 heads: 6,015 agreements and 36 known rank failures (2, 15 and 19 by those same causes), with no other difference. No known failure or readiness refusal counts as agreement. Full conformance remains FAIL.

The tests-first record is incomplete. The first new-test launch failed name resolution (`QNT404`), not an assertion. Before the model edit, six typechecking cases failed semantically (`QNT508`): the board-only rank, ignored priority, board verdict, board cap, failed `blocked_by` read and pushed-head-check cases. Direct/transitive/finished `blocked_by` and running/missing-check assertions have post-implementation negative controls, not pre-edit semantic red evidence. Each of five isolated mutants failed its intended assertion with the unchanged tests, and the corresponding three unmodified-model cases passed.

The `merge-limit-three` definition control now changes only the constant as before, with refreshed comment context: all the other main cases passed (132 of 133 at `1e2e9fca`) and `mergeLimitTest` alone failed. All eleven definition-control patches of that revision apply. No simulate leg, exhaustive leg, full-environment proof or CI timing check ran for this change.

All four code faults were checked, applied, run against their full registered Go test and reversed. Each run exited 1 on an unexpected difference, not merely a known rank failure or readiness refusal: approval-only readiness, reversed board order in `boardOrderInProject`, missing reconciled Dispatch records, and a real window dequeue/queue mismatch, respectively. These are local fault-detection results, not a measured passing `go` leg.

### The merged base-conflict readiness rule in the verdict replay

These are local runs in a development pod (2 CPUs) on 2026-12-06, with Quint 0.35.0, after the base-conflict producer (`PullRequest.Conflicting`) merged into the base. The paragraphs above record the earlier run, when the replay still refused base conflicts. The counts below come from the later run of the same day, with checks read only at an older head treated as unread by the model's `readiness` ("State and definitions", row 6) and the replay's mapping of such checks ("Trace contract for the Go replays").

`TestVerdictAgreesWithTheModel` exited 1 only on readiness-producer refusals: 1,948 states and 7,062 head verdicts compared, 14,175 verdict comparisons, 14,092 agreements, 83 known rank failures (7 cross-project ties, 27 priority-before-board, 49 `blocked_by`) and no other difference. The admission list compared 7,062 heads: 7,026 agreements and 36 known rank failures (2, 15 and 19). It compared 474 head verdicts on facts with an open pull request outside the queue in conflict with the base, and 296 with one in the queue. Eight states were refused, each failing its trace: five required checks running or missing at the head (sampled traces 12, 17, 26, 44 and 49) and three approvals behind a conflict-resolving merge (traces 16, 53 and 57). No state was refused for checks read only at an older head. No state was refused for a base conflict either; the fourteen sampled traces that stopped at one before the base-conflict producer merged now pass. Every scripted run passed, `pushedHeadChecksUnread` and the four base-conflict runs included, and the coverage minimums held: 16 `gives-way` and 2 `waits-for-layer` agreements, 16 head verdicts past the read gap, 24 of a repository never read, and 39 agreements naming unread `checks`.

The run before the decision refused the same number of states, five for checks and three for resolving merges, after 1,926 states and 14,019 comparisons. Its one refusal of checks read only at an older head was sampled trace 26 at state 14: #4 stood approved at its head 5, unqueued, with its checks read only at head 4. The replay now compares that state, and the code agrees with the model: both leave #4's checks unread. Trace 26 then runs on to state 30, where #4's required check is running at its head 5, a refusal of a running check at the head that the older-head refusal had hidden. The other four check refusals are at the states they were at: trace 12 state 7 (#3, running at head 3), trace 17 state 26 (#1, running at head 5), trace 44 state 11 (#2, running at head 8) and trace 49 state 7 (#2, missing at head 2). The 22 more states compared are the 6 of `pushedHeadChecksUnread` and the 16 of trace 26 from state 14 to state 29.

One of the fourteen, sampled trace 36, first reached a refusal at state 22: #2 queued and in conflict with the base, with its approval at head 2 behind a resolving merge. Neither the model's `readiness` nor `Ready` reads the carry of a queued request, so the refusal now applies only where readiness reads the approvals (`approvalReadinessRead`), and trace 36 passes with no difference.

`code-base-conflict-ready` was run by hand before that decision, on a copy of the tree with the patch applied, because the runner gives a code fault no result while the unpatched replay fails. `TestVerdictAgreesWithTheModel` exited 1 with 21 verdict differences and 10 admission-list differences that are neither known rank failures nor refusals; the unpatched run of that tree has none. `baseConflictHolderCleared`, `baseConflictLostObservation` and `baseConflictSettlesReadiness` failed, and `baseConflictQueuedHolder` passed, since a queued request is ready whatever its base conflict. At state 2 of `baseConflictHolderCleared` the code holds #4 by #2, which conflicts with the base, where the model and the rank control both free #4. No full conformance, deep check or CI timing is claimed.

### Earlier readiness and rank evidence

The readiness schema change has a separate semantic red-before control, with the new representation but the old readiness and carry decisions: `quint test merge_window_test.qnt --main=merge_window_test --backend=rust --seed=6540 --max-samples=10 --match='^(baseConflictUnqueuedTest|baseConflictQueuedTest|baseConflictClearedTest|conflictFreeMergeCarriesApprovalTest|resolvingMergeNeedsNewApprovalTest)$' --verbosity=2`.
It exited 1 with three `QNT508` assertion failures: `baseConflictUnqueuedTest`, `baseConflictClearedTest` and `resolvingMergeNeedsNewApprovalTest`; the queued and conflict-free controls passed.
The tables below predate this readiness schema change unless explicitly stated otherwise.
They establish no deep proof, CI timing or production conformance for the added readiness inputs.

The results use the shared runner, pinned Quint 0.35.0 and Rust evaluator 0.8.0.
Development-pod runs use 2 CPUs unless the row says otherwise.
A sample is no proof.
The fast temporal instances passed TLC at `bef502d6` with Apalache 0.62.4 translating them.
No full-environment TLC proof or bounded Apalache verification ran at this revision.
The Go leg at `da4a2663`, whose base includes the queue-conflict fix, still failed as described below.
The remaining rows are archived evidence from before root spec v41, including rows that originally called themselves "This revision". They do not describe the final files of the rank/readiness change. Rows before root spec v37 predate one cross-project board order and the former rank setting. The archived runner rows used the continuing-build-Job change; earlier cap/gap red and green runs used runner commit `24137c8d98440c273a29c633add2e390730eeff9`. Version 41 results are reported separately.

| Command | Result |
| --- | --- |
| Fast exhaustive leg at `bef502d6`, build Job `model-mw-fast-8mfdc` (2026-12-06, amd64, 4 CPUs, 16 GiB): `run merge-window --depth ci --leg exhaustive --jobs 4`, then the same with `--enforce-limit` | Both exited 0: 171.0 s and 161.4 s wall time. Each decided all 9 temporal properties and caught all 4 temporal faults. No FAIL, NORESULT or NOTRUN. Each run kept one worker, a 3 GiB heap and its 240-second bound. |
| Go leg at `da4a2663`, build Job `model-mw-golegs-m52cd` (2026-12-06, amd64, 4 CPUs, 16 GiB, Postgres): `run merge-window --depth ci --leg go --jobs 4`, then the same with `--enforce-limit` | Both exited 1: 541.2 s cold and 232.6 s warm. The verdict replay refused cap/read-gap states. The sequence replay disagreed on sampled trace 13. Captured-trace and sampler tests passed. All four code faults gave NORESULT because their unpatched baselines failed. |
| Archived v37 rank cases: `rankOneBoardOrderAcrossProjectsTest`, `rankPriorityBeforeBoardAcrossProjectsTest`, `rankNoPriorityBelowEveryPriorityTest`, `rankNoIssueLowestTest` against the pre-v37 rank (`quint test --match`, seed 6540, 2026-12-06) | 4 failed; with rank changed, `rankTest` and `nativeStackMixedProjectsTest` also needed new expectations. Version 41 retains the cross-project/no-issue rules, removes the two priority-only cases and adds board-only cases. |
| Archived tests of the removed R19 setting: `rankSettingsTest`, `rankSettingVerdictTest`, `settingsInitTest`, `settingStaysTest`, `tiesChangeVerdictsTest`, `capByBoardAloneTest` against a comparator that ignored the setting (2026-12-06) | 5 failed; the start-only case passed. These six cases are removed under v41's one rule; board-only verdict, cap and rank-control cases replace their applicable assertions. |
| `quint test merge_window_test.qnt` (2026-12-06, 10 samples, seed 6540, before the decision on the equal lender) | 122 passing, 90.8 s |
| This revision: `run merge-window --depth ci --stage typecheck --stage test --jobs 2` (2026-12-06, after the decision on the equal lender) | `PASS merge-window typecheck` for `merge_window_checks.qnt` (14.5 s) and `merge_window_fast.qnt` (14.0 s); `PASS merge-window test: Quint tests passed` (the 122 cases, 2,000 samples, seed 6540, 114.2 s); exit status 0 |
| This revision: `run merge-window --depth ci --stage simulate --jobs 2` (2026-12-06, after the decision on the equal lender) | 41 PASS lines and no FAIL, NORESULT or NOTRUN: the 15 holds with no violation, `noRaceAtCi` and `noRaceInTwoTransitionsAtCi` violated, the 9 witnesses observed, and the 15 faults of model properties each caught; the simulate stage 74.9 s and the faults 103.9 s; exit status 0 |
| This revision: `quint typecheck` of `packages/envoy/internal/dispatch/mergewindow/testdata/model_scenarios.qnt` (2026-12-06) | exit status 0 |
| This revision: the saved race written again (2026-12-06; "Trace contract for the Go replays") | `noRace` violated at the second `lostEnqueueStep`, `raceEntry=true`, `badEntry=false`, setting `priority-first`; with `--max-steps=1`, and the full step at 2,000 samples of one step, no violation |
| Archived v37 verdict replay on a scratch tree carrying #7087, before cap/read-gap producers and version 41 (2026-12-06) | Every scripted run and race passed, including the former `priorityBeforeBoard` scenario; 31 of 64 samples failed on missing producers. The old exclusion counts are historical only: version 41 compares every supported state and counts each of three rank causes separately, never as agreement. |
| Archived `code-board-rank-before-priority.patch` detection on that v37 tree (2026-12-06) | The former `priorityBeforeBoard` scenario failed, exit 1, 187.9 s. The patch and scenario are retired: v41 uses `code-board-order-reversed.patch` and `boardOrderInProject`, because board rank before priority is now the required rule. |
| This revision: `validate` (2026-12-06) | `manifest: valid (3 models)`, exit status 0 |
| This revision: the deep census against `24137c8d` (2026-12-06, a throwaway script that resolves every `deep` property and fault of `24137c8d` and of this revision to its stages, main file, module, init, step, bound, heap and workers, with aliases resolved through the Quint definitions) | `old deep obligations: 81; equal 29, larger 52, missing 0, shrunk 0`; `new deep obligations: 301; 81 cover an old one, 220 are additions` ("Every deep check of `24137c8d` keeps its selector and bound") |
| This revision: `quint typecheck` of every file of the directory (2026-12-06) | each exit status 0 |
| The revision before root spec v37: the 21 new `quint test` cases before the evaluator applied the cap and the give-way (2026-12-06, `quint test --match`, seed 6540) | 16 failed and 5 passed. The five that passed check what the rule before R26 gives as well: two requests freed for two places entering in either order (`capTwoPlacesEitherOrderTest`, `capTwoPlacesOtherOrderTest`), the planted fault no-cap, which is that rule (`capBypassFaultTest`), and the tail removal's own conditions (`tailRemovalMembersTest`, `noExtraTailRemovalTest`). `capRespectedTest` and `capByRankTest` failed at the inspection that names `capRespected` and `capByRank`, and `giveWayAfterGapTest` at the inspection after the gap has passed, where head 4 must get the give-way success |
| The revision before root spec v37: the simulator on `capGapInit` before the evaluator applied the cap and the give-way (2026-12-06, 500 samples of 15 steps) | `capRespected` and `capByRank` violated, each at the first state; `someGaveWay` reached by no trace |
| The revision before root spec v37: the same 21 cases after (2026-12-06) | 21 passed |
| The revision before root spec v37: the review of `dd481897` (2026-12-06): cases before the fixes (`quint test --match`, seed 6540) | Each remaining case failed at its last inspection, or at the first step the old model allowed: `capRespectedReadsThePassTest` (`capRespected` read a Free member at a head whose check fails), `noTailRemovalAfterEntryTest` and `noTailRemovalAfterGiveWayTest` (the removal was still allowed), then, after those fixes, `capBlockedLayerCountsAboveNoOneTest` (`capByRank` counted a layer that waits for its lower layer) and `capTieStopsEqualRanksTest` (`capByRank` let a post free 3 past head 2, ahead of it in the code's order) |
| The revision before root spec v37: the same six cases, the cap and tail cases with them, after the fixes (2026-12-06) | 20 passed: the 14 `cap…Test` cases, `tailRemovalTest`, `tailRemovalMembersTest`, `noExtraTailRemovalTest`, `noTailRemovalDuringGiveWayTest`, `noTailRemovalAfterEntryTest` and `noTailRemovalAfterGiveWayTest` |
| The revision before root spec v37: the review's cases (`review_scratch*.qnt`, outside the repository) on this revision (2026-12-06) | `rvCapRespectedAliasTest`, `rvTailRemovesEntriesAdmittedUnderCapTest` and `rvTailAfterGiveWayTest` fail, as the fixes intend (the last two at `removeTail`, now disabled). `rvCapByRankBlockedLayerTest` fails at its `not(capByRank)`, as the decision intends. `rvNoCapAlsoBreaksEntryTest` fails at its `not(capByRank)`: with no cap applied no one waits, so the decided `capByRank` holds, and `no-cap`'s co-violation of `entryRespectsCurrent` is recorded instead. `rvEarlyGiveWayAlsoBreaksEntryTest`, `rvCapLowestFirstAlsoBreaksEntryTest` and `rvTieStopsLowerTest` pass: two recorded co-violations, and the decided tie order |
| The revision before root spec v37: the three new co-violations, each on a copy with the fault's patch applied (2026-12-06) | `no-cap`, `cap-lowest-first` and `early-give-way` each let a request enter against the sound verdict (`not(entryRespectsCurrent)`) through the patched `evaluate`; the same cases fail on the sound copy; on the `no-cap` copy `capByRank` holds after the patched pass |
| The revision before root spec v37: the simulator, seed 6540, the safety holds after the fixes (2026-12-06) | No violation found: the fixtures from `init`, `capGapInit` and `stackInit`, 1,000 samples of 15 steps each (32.6 s, 35.1 s, 16.8 s); `merge_window_full` and `merge_window_deep`, 500 samples of 30 steps each (31.7 s, 18.2 s) |
| The revision before root spec v37: `run merge-window --depth ci --stage typecheck --stage test --jobs 2` (2026-12-06) | `typecheck` PASS for `merge_window_checks.qnt` (10.9 s) and `merge_window_fast.qnt` (8.9 s); `test` PASS: the 112 cases of `merge_window_test.qnt` at 2,000 samples, seed 6540, 105.1 s; exit status 0 |
| The revision before root spec v37: `run merge-window --depth ci --stage simulate --jobs 2` (2026-12-06) | Simulator on the sixteen fixtures, 2,000 samples of 15 steps, seed 6540, on the 26 `<p>AtCi` aliases. The 15 holds: no violation found (77.4 s). `noRaceAtCi` and `noRaceInTwoTransitionsAtCi`: violated, as they must be (12.2 s and 13.1 s). The 9 witnesses: each observed (29.6 s). The 15 faults of non-temporal properties: each caught, in 13.4 s to 21.6 s ("The fast check at `ci`"). Stage times 77.6 s and 130.5 s, 208.1 s in all; 41 PASS lines and no FAIL, NORESULT or NOTRUN; exit status 0 |
| The simulator on `capGapInit` and on `merge_window_full` (2026-12-06, `quint run`, seed 6540, before the review's fixes) | `capGapInit`, 1,000 samples of 15 steps, the 15 holds: no violation found (21.4 s); with no invariant, `someGaveWay` observed in 66 of 1,000 traces. `merge_window_full`, 500 samples of at most 30 steps, the 15 holds: no violation found (32.2 s) |
| This revision: `list`, `select --depth ci --model merge-window` and `--depth deep` (2026-12-06) | `list` exit status 0. `ci`: the four legs, `merge-window/simulate`, `merge-window/exhaustive` (Java), `merge-window/tests` and `merge-window/go` (PostgreSQL); `deep`: one entry, `merge-window` (Java, PostgreSQL) |
| This revision: `reads` and `go -C tools test -count=1 -run '^(TestRepositoryManifest\|TestRepositoryReadsAreCurrent)$' ./models/...` (2026-12-06) | `reads` prints the committed `../reads.txt`, unchanged; `--- PASS: TestRepositoryManifest` and `--- PASS: TestRepositoryReadsAreCurrent` |
| `run merge-window --depth ci --stage test --jobs 1` (2026-12-06, before the queue cap and the read gap) | `test` PASS: the 85 cases of `merge_window_test.qnt` at 2,000 samples, seed 6540, 69.6 s |
| `validate` (2026-12-05) | `manifest: valid (3 models)`. It is no proof: it checks paths, declarations, bounds and that each fault patch applies |
| `run merge-window --depth ci --stage test --jobs 1` (2026-12-05) | `test` PASS: all 80 cases of `merge_window_test.qnt` at 10,000 samples, seed 6540, 175.9 s |
| `run merge-window --depth sim --seed 6540 --samples 2000 --steps 30 --jobs 2` (2026-12-04) | Simulator on `merge_window_full`, 2,000 samples of at most 30 steps. The 12 non-temporal holds: no violation found (one run, 84.5 s). `noRace` and `noRaceInTwoTransitions`: violated, as they must be (7.9 s and 7.3 s). The 8 witnesses: each observed (one run, 23.4 s). Eleven faults caught, each in 5.9 s to 15.7 s. `unread-as-none`: NOTRUN, no deciding trace in 2,000 samples, which is one reason the fast check samples the fixtures. Exit status 3 |

At `deep`, `job` prints one build Job per row: 1,800 seconds of setup plus the row's own bound, with the row's heap. At `ci` it prints one Job for the exhaustive stage, which the fast check does not need, since CI runs the `exhaustive` leg itself.

## Measurements of earlier revisions

None of these is a result of this revision. Each was measured at an earlier model revision, mostly in Kubernetes build Jobs, through a runner that this directory no longer carries. They are recorded as the baseline for the rows of "Every original check and where it runs". Seconds are wall-clock seconds of the whole check.

### Fixtures (`merge_window_checks`), TLC

- Before the stack step, with 4 workers and 4 GiB: the combined run of the six safety properties and `noRaceInOneTransition` held over 243,212 distinct states in 79 s. `staleBecomesCurrent` held in 219 s, `holderEventuallyReleased` in 173 s, `readyReachesQueue` in 327 s and `topReachesQueue` in 335 s, each over 243,212 distinct states.
- At the stack step, with 4 workers, 4 GiB and a 1,800-second bound per check:
  - Every hold safety property passed in simulation and in TLC. The seven faults that name one were caught in both, and every violate property and witness gave its trace.
  - `topReachesQueue` failed with a four-state counterexample on `stack-rank` (6,908 distinct states, depth 7, 64 s), the no-inheritance deadlock.
  - `staleBecomesCurrent`, `holderEventuallyReleased` and `readyReachesQueue` gave no result within 1,800 seconds (473,396, 495,430 and 211,941 distinct states, with 31,684, 15,654 and 57,026 left on the queue). The combined hold run, with 8 workers and 16 GiB, counted 510,119 distinct states in 383 s.

### Full environment (`merge_window_deep`), TLC

The combined run of the six safety properties and `noRaceInOneTransition` used 90 workers and a 256 GiB heap on 96 cores. It gave **no result**: it was stopped after 30 minutes, still at breadth-first depth 9 of behaviors that run to about 40 transitions.

| Minutes | Distinct states | Left on the queue |
| --- | --- | --- |
| 4 | 27,329,442 | 25,773,457 |
| 14 | 93,299,627 | 87,072,533 |
| 29 | 188,950,837 | 174,984,877 |

The queue grew almost as fast as the states found. Extrapolated from this growth, one exhaustive run would not finish within 350 minutes on that machine. That is an extrapolation, not a run to the bound.

With 30 workers on 32 cores:

| Check | Result | Distinct states | Seconds |
| --- | --- | --- | --- |
| `staleWithoutEvaluator` | Violated | 3,242,215 | 381 |
| `staleWithoutReconcile` | Violated | 1,539,775 | 198 |
| `holderWithoutEvaluator` | Violated | 3,617,527 | 316 |
| `readyWithoutMerger` | Violated | 771,056 | 76 |
| `topWithoutMerger` | Violated | 651,106 | 77 |
| `noRace` | Violated | 14,725 | 9 |
| `noRaceInTwoTransitions` | Violated | 15,255 | 8 |
| `someEntered`, `someHeld`, `someFreed`, `someLanded` | Each observed | 3,166; 3,186; 5,065,556; 210,282 | 8, 9, 76, 11 |
| `own-push-only` on `staleBecomesCurrent` | Caught | 2,681,317 | 321 |
| `approval-only`, `window-dequeues`, `unread-as-none`, `ignore-conflicts` | Caught | 82,607; 209,559; 2,037,536; 18,672 | 9, 12, 29, 9 |
| `shared-head-per-member` on `topReachesQueue`, every R5 action | No result at 3,600 s | 21.2 million | 3,600 |

With `stepWithin(K)`, 90 workers and a 256 GiB heap:
- At K = 1, all four temporal holds held over 3,540,046 distinct states, depth 15, in 47.9 minutes.
- At K = 2 the run gave no result at 60 minutes, still at depth 9, with 7,529,502 distinct states.
- `shared-head-per-member` was caught at K = 3 (19,439,394 distinct states, 4,006 s). At K = 4 it gave no result at 7,200 s (37,380,376 distinct states, depth 7).
- The `stuckTop` search found the fault's state in 21 s. The sound model gave no violation in 210 s at K = 3 and in 203 s at K = 4.

### Other runs

- `race_bounds`, with 4 workers and 4 GiB:
  - `depthOne`: no violation of `noRace` (308 states, 7 s).
  - `depthTwo`: a two-transition counterexample (2,193 states, 8 s).
  - `depthThree`: no violation of the six safety properties (2,604,608 states, 345 s).
- `temporal_scenarios`:
  - `failed-holder`: the three temporal properties held (1,281 states, 10 s).
  - `queue-only`: the three temporal properties held (12,232 states, 32 s).
- Apalache 0.62.4, one solver thread:
  - Historical predicate: `init` met `inductiveInvariant` in 201 s. This is not a pass of the current predicate.
  - Historical predicate: `inductiveInvariant` implied the six safety properties in 1,096 s. This is not a pass of the current predicate.
  - `step` keeps `inductiveInvariant`: no result at 4 hours. Each step part: no result at 2 h 15 min. The `approval-only` control: no result at 2 h 36 min.
  - Every `holdersInvariant` obligation gave no result within 1 h 51 min to 1 h 54 min.
  - Every step check stopped during Apalache's start-state check of conjunct 58 or 59. By its cost, conjunct 59 is the posts lemma's comparison of the posts with `postAll` of the pass's facts. [Inference: Apalache does not print a conjunct's name.]
  - Representations not tried yet, each a change to the proof and not to the statement: a ghost variable holding the last pass's facts; a step obligation per head and per request; a proof of the step obligations outside Apalache, from the same definitions.
- Veil is not a backend of the shared runner. On an earlier version of the model, Veil's symbolic mode refused the model (`an uncertified fold dependency exists is not supported`), and Quint 0.35.0's collector for Veil output (`dist/src/veil.js`) cut a long native counterexample into a run with no result.

### Fault co-violations: the complete historical observation matrix

Each planted fault must violate the one property it names ("Planted faults").
A fault may also break another property that follows from the same change.
M3 requires each such co-violation to be listed with the property and the reason; an unlisted violation, deadlock or checker error fails the run.
The manifest registers this matrix as each fault's `checks` ([the archived entry's parts](#archived-runner-inventory-at-the-first-parent)): an existing hold property, an explicit `simulate` or `exhaustive` stage, and, for a permitted co-violation, its reason, which permits but does not require a second counterexample.
A permitted row that stays clean is reported `not observed`, never a detection.

This is the complete observation universe. Every safety property and `noRaceInOneTransition` was sampled against each fault on the full model (`merge_window_full`), and the temporal properties a fault does not name were checked in TLC on the fixtures or the scenarios named. The seconds are historical, measured at `bce832156ee`; the R25 row is expected from the source inventory, not measured at this revision (a sampled row is no proof). Every row maps to an actual registered property with its own unpatched baseline, never a README-only alias.

| Fault (primary) | Also violates (tool, seconds) | Reason | Holds (tool) |
| --- | --- | --- | --- |
| `own-push-only` (`staleBecomesCurrent`; carried by `own-push-only-on-fixtures`) | `holderEventuallyReleased` (TLC, fixtures, 18.599); `topReachesQueue` (TLC, fixtures, 18.466) | With no reevaluation, an obsolete holder stays posted, and the top request's post never turns to a pass | The six safety properties and `noRaceInOneTransition` (simulator); `readyReachesQueue` (TLC, fixtures, 32.897) |
| `approval-only` (`holdersReady`; carried by `approval-only-on-fixtures`) | `highestNeverHeld` (simulator, 4.621); `holdersHigher` (simulator, 21.332); `holderEventuallyReleased` (TLC, `failed-holder`, 12.018) | A non-ready approved request can hold the highest-ranked ready request; reading a failed-check request as ready, it judges a shared head at that request's rank and names a holder that does not outrank the member it holds; a holder whose required check failed while its approval stays is named for ever | `entryRespectsCurrent`, `holdersConflict`, `windowNeverDequeues`, `noRaceInOneTransition` (simulator); `staleBecomesCurrent`, `readyReachesQueue` (TLC, `failed-holder`) |
| `window-dequeues` (`windowNeverDequeues`; carried by `window-dequeues-on-fixtures`) | `holderEventuallyReleased` (TLC, `queue-only`, 22.678); `staleBecomesCurrent` (TLC, `queue-only`, 15.643) | Removing and readmitting a queue-only-ready holder can keep its held verdict for ever; alternating queued subsets at evaluation can keep every posted snapshot stale | The other five safety properties and `noRaceInOneTransition` (simulator); `readyReachesQueue` (TLC, `queue-only`, 74.410) |
| `unread-as-none` (`entryRespectsCurrent`) | `holdersHigher` (simulator, 4.619); `highestNeverHeld` (simulator, 6.360) | Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request | `holdersReady`, `holdersConflict`, `windowNeverDequeues`, `noRaceInOneTransition` (simulator) |
| `ignore-conflicts` (`holdersConflict`) | `entryRespectsCurrent` (simulator; not at `bce832156ee`, found after the queue cap at `a2af879c`, `71f4370f` and `0796ad3f`) | The fault makes every pair of heads conflict, so a ready request that the sound rule frees is held, and its place under the cap goes to a request lower in the cap's order, which posts Free and current and enters; `enter` sets `badEntry` because the sound verdict of the current facts makes that request wait for the cap | `holdersReady`, `holdersHigher`, `highestNeverHeld`, `windowNeverDequeues`, `noRaceInOneTransition` (simulator) |
| `shared-head-per-member` (`topReachesQueue`) | `holdersHigher` (simulator, 4.561) | Each request at a shared head keeps its own verdict, so a request below the top is held by one that does not outrank the top | The other five safety properties and `noRaceInOneTransition` (simulator) |
| `no-queue-hold` (`queuedConflictNeverFree`, R25) | `entryRespectsCurrent` (expected, not measured) | The sound rule holds the ready request whose head conflicts with a queued entry (`queueHoldFaultTest`); the faulty rule frees it, so it posts Free and current and is admissible, and `enter` sets `badEntry` because the sound `evaluateHeadIn` of the current facts still holds it | The other five safety properties and `noRaceInOneTransition` (simulator) |
| `reconcile-dequeues` (`windowNeverDequeues`) | none observed | None: the removal is a window step that the monitor sees, and no other hold reads it | No negative witness for the other eleven safety holds in 2,000 fixture traces of at most 15 steps, seed 6540 (56.118 s); temporal co-violations not checked |
| `lower-rank-holds` (`highestNeverHeld`; carried by `lower-rank-holds-on-fixtures`) | `holdersHigher` (negative-witness simulator, 62.802 s) | Ignoring rank can name an unqueued holder that does not outrank the subject. | No negative witness for the other ten safety holds in the same 2,000-trace sample |
| `entry-collapses-race` (`noRaceInOneTransition`) | none observed | None: the approval and the admission fall into one step, and no other hold reads the step | No negative witness for the other eleven safety holds in the same 2,000-trace sample (54.256 s) |
| `entry-never-queues` (`readyReachesQueue`; carried by `entry-never-queues-on-fixtures`) | none observed; `staleBecomesCurrent` holds (TLC, `merge_window_fast_holder`, 26 states, 3.167 s) | None: a fair entry wakes the evaluator but loses the queue write, so a continuously eligible request can stay outside forever | No negative witness for any of the twelve safety holds in the 2,000-trace sample (67.836 s) |
| `never-release-holder` (`holderEventuallyReleased`; carried by `never-release-holder-on-fixtures`) | `holdersReady`, `holdersHigher`, `holdersConflict`, `highestNeverHeld` (negative-witness simulator, 52.676 s) | The four reasons of the manifest's `never-release-holder-on-fixtures`: a retained hold can keep a blocker whose required checks failed or whose request closed, that no longer outranks the subject, whose directional conflict edge no longer exists, or that leaves the now-highest ready request held. `staleBecomesCurrent` holds (TLC, 53 states, 2.581 s) | No negative witness for the other eight safety holds in the 2,000-trace sample |

The last five rows are not historical.
They are the observations of the five faults added for the holds that had none (2026-12-08, on a locked 2-CPU pod): the reasons in the manifest's `checks` are the reasons of the rows, and a property without a reason there must hold.
The negative-witness censuses ran with no invariant enabled and are sampled observations, never exhaustive proofs that the listed unaffected holds cannot fail.
The `topReachesQueue` co-violation that these faults are expected to cause is [INFERENCE], not measured, and is not registered.

`holdersHigher` first required a holder to outrank every top request at a head. With two tied top requests each held by a different holder, that form fails without any fault, and the `ignore-conflicts` sweep found such a state (13.550 s). The property now asks that a holder outrank one of the top requests, and the same run then holds (32.983 s). The simulator's "no violation" rows are sampled evidence, not a proof that a fault has no other effect in the full model.

The original tied-top run's trace and exact source remain unavailable.
Its historical timings above do not measure the reconstruction.
`merge_window_five_test::tiedTopsWithDifferentRunRanksTest` is the regression for that reconstructed finding: constructed by a directed run, not found by search.
It uses eight model actions from `init`, with no directly assigned state.
Requests 3 and 5 tie at head 3 but land different runs, `[4, 3]` and `[5]`.
Holder 1 holds request 3 through layer 4, while holder 2 holds request 5.
The head names both holders on both members.
The test asserts `holdersHigher` and `safety`, and rejects the old outer-`forall` predicate for holder 2 on members 3 and 5.
The `holders-higher-forall` definition control restores only that quantifier, which the search instances with at most four requests cannot distinguish.

The deep proof Job at `71f4370f` found `holdersHigher` violated under `ignore-conflicts`. The sound model also breaks that form of the property: a member that keeps its own verdict at a shared head, because its own reviews are unread, is held by a request that ranks above it but not above the head's top (`unreadMemberJudgedAtOwnRankTest`). The property judges such a member at its own ranks, as `evaluateHeadIn` does (`judgedFor`), so `holdersHigher` stays a must-hold observation of `ignore-conflicts`.

Each row is carried by its fault's `<fault>-on-fixtures` fault at `deep`, and each observation is registered in the scope it was measured in:

- "simulator" is the `simulate` stage on the original property, which samples the full model (`merge_window_full`); the observations were measured at the `ci` depth of their revision, and the `deep` depth samples it with 50,000 samples of 30 steps.

- "TLC, fixtures" is the `exhaustive` stage on the twelve fixtures of `merge_window_checks`, through the alias `<p>OnFixtures`.

- "TLC, `failed-holder`" and "TLC, `queue-only`" are the `exhaustive` stage on the alias `<p>OnFailedHolder` or `<p>OnQueueOnly`, from that fixture's init and step.

- An expected safety co-violation is registered in `simulate`, the scope of every safety observation.

Each reason is the matrix's reason, word for word, on every co-violation row of its fault.
No induction alias is in the matrix.

### Bounds below the archived need, for the runner coordination

Plan v25 asks for bounds with measured margin and, where they cannot fit, a record of the runs that exceed them.
The following measurements record bounds below the archived need.
NORESULT is never a pass, so none of these narrows a proof.

| Manifest bound | Row | Archived need |
| --- | --- | --- |
| `deep` fault 300 s | the original faults on non-temporal properties, when the simulator misses them and TLC decides on the full environment | archived: `approval-only`, `window-dequeues`, `unread-as-none` and `ignore-conflicts` in 9 to 29 s with 30 workers; the stack faults have no full-environment run |
| 1,800 s on `own-push-only-on-fixtures` and `shared-head-per-member-on-fixtures`, faults on temporal properties | the fault bound these rows ran with | the fixture temporal holds they patch carry 12,900 s by the same reasoning |
| `deep` hold group 17,200 s | none now: the full environment's holds, `<p>Deep` (`holds.txt`), run no TLC hold search, and their unpatched rows come from their induction proofs ("Results from induction and from TLC") | the replaced search gave no result at 30 min with 90 workers, and was extrapolated not to finish within 350 min on that machine; a hold takes no bound of its own |
| one build Job, 86,400 s with its 1,800 s of setup, for a row that runs a simulation | none now: `holds:merge_window_checks.qnt:merge_window_checks`, `staleBecomesCurrentOnFixtures` and `topReachesQueueOnFixtures` continue across Jobs ([Continuation](../README.md#continuation)): each 6,300-second simulation fits one Job, a later Job reuses the record of every check that ended (`done.json`, `.github/scripts/model-process.py`), and a TLC check resumes from its checkpoint | 314,590 s, 150,600 s and 106,500 s: their matrix faults' `simulate` observations and baselines each take a 6,300-second simulation |

Before this change, with the census rows at `ci`, `validate` counted 17,680 s at `deep`, and `job merge-window --depth ci --stage exhaustive` set a deadline of 1,750,510 seconds.
Each Apalache row now names its archived heap, of 12 to 200 GiB; the build classes measured on 2026-12-05 admitted 16 CPUs and 240 GiB and committed a 200 GiB heap.
