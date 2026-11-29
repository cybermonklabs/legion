# Merge-window model

This Quint model separates the rule for a merge-window verdict from the evaluator that posts it. The evaluator computes from the facts Dispatch has recorded, which can lack a lost GitHub event, and a posted verdict can be stale. Safety is checked against **every current posted verdict**: a post whose recorded facts equal the window's inputs as they are. The accepted race deliberately ignores that observation boundary.

This is a design model, not a proof of the Go implementation. No property has a binding Go test in this change. Stacks, verdict replay against Go, and sequence conformance are separate changes. The models pipeline (dispatch://INFRA-6551) is not on `main` yet, so its manifest entry for this model is the fenced block at the end of this document, in the pipeline's manifest format.

A model comment `plan-window:N` cites line N of dispatch://INFRA-6534/artifact/plan-window-md at version 6, the window plan whose rule the model follows.

## Files and tools

- `merge_window.qnt`: records, pure definitions, environment and system actions, properties, and fairness controls, over two constants: the instance's requests `PRS` and heads `HEADS`. Its `init` and `step` are the full model. Every other module instantiates it.
- `merge_window_checks.qnt`: two of the pipeline's modules, on requests 1 to 4 and heads 1 to 8. `merge_window_full` is the full model with a transition counter, which the simulator samples. `merge_window_checks` is TLC's at the `ci` depth: five fixed starting states chosen at init, each with one environment action, one for each property or planted fault the others cannot reach. Each module names the properties of `merge_window.qnt`, so both tools check one text, and each adds the race's two length bounds.
- `merge_window_deep.qnt`: the full environment, `merge_window_deep`: every environment action of R5 with its bound and the one lost event, on requests 1, 2 and 4 and heads 1 to 6, with GitHub's merge queue taken by its effects ("The deep module", below). It names every property of `merge_window.qnt` and adds the race's length bounds, the bounded steps `stepWithin(K)`, the step's six parts, and the two inductive invariants with their Apalache starts. It is not in the manifest: no run of its exhaustive check has finished (below).
- `merge_window_test.qnt`: 23 executable cases for rank, readiness, unread facts, shared heads (including the deadlock trace under the old and the decided rule), the conflict catalog, a lost event and its reconcile, a failed conflict read, admission, the build and merge limits, and all modeled queue-exit causes.
- `faults/`: six planted faults, each a repository-root `-p1` diff that changes only the evaluator's call. Definitions used by the properties do not change. Five are the spec's (R4); `shared-head-per-member` restores the shared-head rule from before the decision, as the control that must deadlock.
- `race_bounds.qnt`: bounds **all** transitions of the full model: the race's minimality there, and a bounded exhaustive check of the safety properties. Its terminal state stutters. It is not in the manifest, because the pipeline checks every property in one exhaustive module.
- `temporal_scenarios.qnt`: two four-request fixtures that show the temporal co-violations of the approval-only and window-dequeues faults. They are not in the manifest.
- `traces/accepted-race.itf.json`: a two-transition race in Informal Trace Format (ITF), with the simulator's action names and nondeterministic choices. It is a run of `merge_window_full`, so its variables are `merge_window_full::W::state` and `transitions`.
- `runs/`: the scripts that produced the results below outside the pipeline. `run-checks.sh` fetches the pipeline's commit (`PIPE`) and the model's (`MODEL`) from the public repository, installs the pinned tools with `models.py tools --java`, and runs each line `label|fault|flags` of `CHECKS` as `quint verify` on `MAIN` and `MODULE` with TLC (`WORKERS`, `HEAP`) or Apalache (`BACKEND=apalache`, `HEAP` as its JVM heap), each within `BOUND` seconds; it prints each run's result lines and its whole log gzipped in base64. `read-results.py` reads those logs with the pipeline's own verdict functions. `run-pipeline.sh` adds this README's manifest entry to the pipeline's checkout and runs `models.py validate` and `run`. `checks/` holds the check lists: `merge_window_deep.qnt` for all but `ci-states` (`merge_window_checks.qnt`), `race` (`race_bounds.qnt`) and `scenarios` (`temporal_scenarios.qnt`). Any container image with Debian's APT runs them, for example as a Kubernetes Job.

The tools are Quint **0.35.0**, its Rust evaluator **v0.8.0**, and TLC as Quint's TLC backend runs it: `tlc2.TLC` from the `apalache.jar` of Apalache **0.62.4**. Quint 0.35.0 names that release itself (`DEFAULT_APALACHE_VERSION_TAG = '0.62.4'`, `dist/src/apalache.js`), and `findApalacheJar` (`dist/src/tlc.js`) reads `QUINT_HOME/apalache-dist-0.62.4/apalache/lib/apalache.jar`. Quint downloads both the evaluator and Apalache with no checksum, so both were placed in advance after a checksum:

| Archive | SHA-256 | Placed at |
| --- | --- | --- |
| `quint_evaluator-x86_64-unknown-linux-gnu.tar.gz` | `774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51` | `QUINT_HOME/rust-evaluator-v0.8.0/` |
| `apalache.tgz` of Apalache v0.62.4 (GitHub's release-asset digest) | `8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2` | `QUINT_HOME/apalache-dist-0.62.4/` |

This round's results come from the pipeline's own pinned tools: `python3 tests/models/models.py tools --java` of `legion/INFRA-6551` at `0c9f935f55d` checks each archive against its pin and installs Quint, the evaluator and Apalache with the Temurin JRE 21.0.13.1. TLC ran with them in Kubernetes build Jobs (below), which fetch both commits from the public repository. A run that its bound stops has no result and is never a pass.

```sh
export MODELS_TOOLS_DIR=$(mktemp -d)
python3 tests/models/models.py tools --java   # prints QUINT, QUINT_HOME, JAVA_HOME and APALACHE_VERSION
```

Veil is not a backend of the models pipeline (dispatch://INFRA-6551/spec, Decisions). No result in this document comes from Veil, and Veil was not run on this version of the model. Its two gaps, measured on the previous version, stay recorded as Veil's own: its symbolic mode refused the model (`an uncertified fold dependency exists is not supported`), and Quint 0.35.0's collector for Veil output (`dist/src/veil.js`) cut a long native counterexample into a run with no result.

All commands below run from this directory. Use `--n-threads=1` on the simulator: the default used every visible processor on the measured host and was slower for this model. Quint's TLC backend leaves Apalache's translation in `_apalache-out/` here; it is output, so delete it and never commit it.

## State and definitions

`Facts.prs` has the instance's numbered pull requests: 1 to 4, or 1, 2 and 4 in the deep module. `DeliveryRank` keeps known/unread, issue presence, issue key, project, resolved priority, and the issue's own board rank. `compareRank` orders assigned priority first, uses board rank only within one project, treats equal priority across projects as equal, and puts an issue without priority above a request without an issue. The integer 5 represents an unassigned priority, not an additional assigned priority. The finite strings keep byte order, including `B` before `a`.

`readiness` returns plan-window's `Readiness`: ready or not, and the fact it could not read. It follows the rows of `TestReadyPullRequest` (plan-window:311-325) in this order:

1. A queued request is ready, whatever is unread.
2. `factsHead != head` gives Unread `state`.
3. An unread `reviews` entry gives Unread `reviews`.
4. With no approval at the head, and none carried to it through forward merges, the request is not ready and nothing is unread: Ready needs no checks fact for it. The reconcile reads checks only for a request approved at its head or queued (plan-window:305).
5. No checks fact (`checksHead == 0`, the code's `ChecksHead == ""`) or an unread `checks` entry gives Unread `checks`.
6. Otherwise a required check failed at the head makes it not ready. Checks read at an older head show no failure at this head, so the request is ready (plan-window:314).

A request approved only at an older head is still a subject of the window; it is not ready as a holder. `admissible` is a separate abstraction of GitHub's admission: a subject with no failed required check and a passing posted head verdict can enter, including one with an old approval. Other GitHub admission requirements are assumed satisfied at that entry.

The directional conflict relation is over `(change head, protected head)`: the conflict worker's answers at `Facts.base`. A push changes answers involving its new head, preserving answers for unchanged inputs. Reusing a head already present reuses its answers. A merge to main changes the base and can change all answers. The answer catalog (`CATALOG`) is the initial edges, no edges, or every pair of **distinct** heads: a commit never conflicts with itself, since git's merge-tree of two identical commits finds no conflict.

`judge` follows plan-window's `Evaluate` steps 3 to 5 (plan-window:399-405) with every trunk `main`. A request Q counts against P when it is ready (a holder) or its readiness has an unread fact, it is at another head, and it is ranked above P or either rank is unknown. A conflict answer names a holder, an unknown rank, or the state of an unread Q. A missing answer names the state of an unread Q and the conflict for any other Q. `state.posted` is keyed by head and keeps both the verdict and the complete `Facts` used for it. All eight bounded heads are checked for current posted verdicts.

`evaluateHead` follows R6 as dispatch://INFRA-6534/spec version 15 states it, the decision on the model's shared-head deadlock (dispatch://INFRA-6534/ask/34e1c14e-b0fc-4e31-abf5-08e2dd427531). A head that several pull requests share is judged once, at the rank of the highest-ranked ready pull request at it (`topsAt`); it is held only by a ready pull request ranked above that one, and every pull request at the head shows that verdict, a queued one keeping Queued. When none at the head is ready, each keeps its own verdict, and the head fails when one is Held or Not judged. Two top requests can tie (equal priority in different projects); then the head is judged at each and is held only when every top request is held, the reading that the decided property "the top ready pull request reaches the queue" (`topReachesQueue`) requires. The rule before the decision stays as `evaluateHeadWith(..., perMember = true)`, the control that must deadlock.

### The window's inputs, Dispatch's records and a lost event

`state.facts` is the window's inputs as they are: GitHub's facts, Dispatch's own ranks and issue links, and Dispatch's failed reads. `state.recorded` is what Dispatch holds and the evaluator reads. A GitHub event is delivered or lost:

- Delivered, it writes its own fact into `recorded` and wakes the evaluator, as plan-window's tables and trigger do (plan-window:113, 282-287). A review writes the approval at GitHub's head; a settlement writes the failed checks and their head; `synchronize` writes the head and takes the request out of the queue; `enqueued`, `dequeued`, a close, a reopen, a landing and a push to main write theirs.
- Lost, it writes nothing and wakes nothing. A later event of another kind does not carry the lost fact. Only the reconcile's read of GitHub records it, as plan-window's backstops do (plan-window:32-37, 300-307).

Rank and issue-link changes are Dispatch's own records (`api.EventsChannel`, plan-window:44), and a failed read is Dispatch's own write, so neither can be lost. `reconcile` stands for the window reconcile and the delivery reconcile's head pass (`delivery/reconcile.go`, `reconcilePullRequestHeads`): it records GitHub's facts, clears the unread entries its reads cover, and schedules an evaluation. It is enabled while Dispatch's records differ from the inputs or an unread entry stands.

The evaluator posts from `recorded`. A post made on records that lack a lost event is never current, so the properties do not read it, and `staleBecomesCurrent` requires the reconcile and a later evaluation to replace it.

A failed read marks a request's rank or issue link, its `reviews` or `checks`, or the conflict answer for the pair the evaluator asks: the heads Dispatch holds for request n and another request q. A pass asks every needed conflict question again (plan-window:409): the pass after a failed answer reads it again, and that answer no longer fails. A pass that posts with a failed answer schedules the next pass.

Computation and posting are one atomic model step. Overlapping passes, partial write failures, and reordered responses inside a pass are not modeled.

### The queue

The external queue builds consecutive prefix groups in order, with independent group results and at most `BUILD_LIMIT = 3` groups. GitHub merges the front of a passed group, at most `MERGE_LIMIT = 2` requests: a passed group of three lands two and leaves the third queued, and the groups are rebuilt. A failed or timed-out group ejects its final request. Queue changes invalidate built groups. A queue exit records both its members and its cause: landed, closed, group failed, group timed out, head pushed, or removed by a person. Evaluation's no-removal observation compares the queue before and after that firing step; it does not trust a persistent exit-cause label.

## Bounds and fairness

The unrestricted initial state has four open subjects, two initially ready, two projects, distinct heads, and a directional conflict relation. This is one explicitly chosen finite initial configuration, not enumeration of every possible initial configuration. The deep module starts from the same state without request 3.

| State | Bound |
| --- | --- |
| Pull requests | 1, 2, 3, 4; the deep module 1, 2, 4 |
| Assigned priorities | 0, 1; unassigned is encoded as 5 |
| Projects | `A`, `B` |
| Board ranks | `B`, `U`, `V`, `a` |
| Heads | 1 through 8; the deep module 1 through 6; sharing a head is allowed |
| Main/base versions | Initial 0, at most five advances: one external advance and at most four queue merges (three with three requests) |
| Required checks | One representative check, `ci-ok`; `merge-window` and optional checks do not count as failed required checks |
| Concurrent built groups / requests merged at once | 3 / 2; the deep module takes a group's landing or ejection as one step ("The deep module") |
| Push; approval; dismissal; check result; rank change; issue-link change; close; reopen; failed read; person's removal; external main advance | Each at most once per behavior, across all requests |
| Lost event | At most one per behavior, on any GitHub event: a review, a settlement, a push, a close, a reopen, a push to main, an entry, a landing, an ejection or a person's removal |
| Passed group results | Not counted. A built group passes at most once, and groups are built again only after a queue change (an entry, a landing, an ejection, a push, a close or a person's removal), of which a behavior has finitely many |
| Failed / timed-out group results | At most one of each per behavior |
| All environment actions together | At most 14 per behavior, the sum of the per-kind bounds |

System actions do not spend the environment budget, except that a lost event on a queue move spends the one loss. Queue-result counters are separate from pushes and check results. A stutter is always available, including after all finite work is exhausted; termination of the bounded environment is not reported as a deadlock.

Three parts of the state are kept lean so that TLC can enumerate it, none of which a property reads. A post for a head with no subject is stored in one canonical form, since every reader asks `present` first; before, each pass left a different copy of the facts there. Passed group results carry no counter; before, a counter up to 64 told apart states that were otherwise the same. The earlier total counter `envCount` is gone too: it was the sum of the per-kind counters. The witnesses' history is kept as flags: `entered` and `freed` say whether a request entered and whether a held member was freed, and the set of held members `wasHeld`, which `freed` needs, is emptied once `freed` is set. The witnesses read only these facts, and before, the sets of requests told apart states that were otherwise the same.

The temporal properties assume weak fairness of these actions:

- `evaluate`: a continuously pending pass eventually runs.
- `reconcile`: a continuously needed read of GitHub eventually happens.
- `enterN(n)` for each request n: a continuously admissible request eventually enters. Each chooses inside whether its `enqueued` event is delivered.
- `build`, `resolveGroup`, `mergeGroup`, `ejectGroup`: continuously enabled queue work eventually happens. Fairness includes obtaining a group result, not only processing a result already received. The deep module, which has no group steps, assumes weak fairness of `queueResult`: a nonempty queue eventually lands or ejects a request, which is what the four give.

These assumptions permit arbitrary finite lag; there is no wall-clock deadline. Without the corresponding fairness, lag may be infinite. The environment bounds prevent perpetual pushes or readiness changes from being mistaken for a failure of the window's progress rule. Each property is written `fairness implies property`, the form Quint's TLC backend checks as a TLC `PROPERTY`.

| Temporal property | Removed fairness in its negative control |
| --- | --- |
| `staleBecomesCurrent` | `staleWithoutEvaluator` removes `evaluate`; `staleWithoutReconcile` separately removes `reconcile` |
| `holderEventuallyReleased` | `holderWithoutEvaluator` removes `evaluate` |
| `readyReachesQueue` | `readyWithoutMerger` removes every request's entry |
| `topReachesQueue` | `topWithoutMerger` removes every request's entry |

`holderEventuallyReleased` is stated for held request 4 and holder 2. It requires a later posted verdict not naming 2 after 2 stops being ready; merges and closes stop readiness. `readyReachesQueue` checks each request and observes actual queue membership, not a history flag saying it entered once before. `topReachesQueue` checks each request: one that is ready with no ready request ranked strictly above it reaches the queue, unless it stops being that first. Each temporal property's body (`staleSettles`, `readyEnters`, `holderReleased`, `topEnters`) is written once in `merge_window.qnt`, and each module that runs it states it under its own fairness.

### The deep module

`merge_window_deep` is the full environment for TLC: every environment action of R5 with its per-behavior bound and the one lost event, with the evaluator, the reconcile, every request's merger, the queue and the stutter. It instantiates `merge_window` and names its properties, so a planted fault patches the call it runs, and each property reads the same definitions as in the simulator's module. It reduces the state in three ways, and none loses a behavior that a property reads:

- **Three requests: 1, 2 and 4.** R3 allows 3 to 4. These three keep both assigned priorities (1 at P0; 2 and 4 at P1), a ready holder above a held subject that conflicts with it (2 over 4, the pair that `holderEventuallyReleased` names), the race (1 enters and its `enqueued` event is lost, then 2 enters on its stale Free post), and the shared-head deadlock of the old rule (main moves so that every pair of distinct heads conflicts, 1 moves to P1 at board rank V between 2 and 4 and is approved, 4 is pushed onto 2's head). Project B is reached by a change of issue link. Head 3 stays as a head with no request and its initial conflict answer (3, 2).
- **Heads 1 to 6.** Head 5 is the older head of the approvals of 1 and 4, so a push there brings an approval to the head. Heads 6, 7 and 8 carry no request, no approval and no initial conflict answer, and every catalog answer treats them alike (no edge, or an edge with every other head). A behavior pushes at most once, so it reaches at most one of them, and a behavior that pushes to 7 or 8 is the behavior that pushes to 6 with the head renamed: every property reads a head only through the requests at it, and a post for a head with no subject is the same canonical post. No such symmetry holds among the requests: each starts with its own rank, approval and conflicts.
- **GitHub's merge queue by its effects.** In the full model a group is built, gets its result and is merged or ejected in separate steps. With three requests every prefix group fits under `BUILD_LIMIT = 3`, so the effects that group steps can have on the queue are exactly these: the first request lands, the first two land (`MERGE_LIMIT = 2` binds on a group of three), or the request at any place is ejected for a failed or a timed-out group, at most one of each per behavior. The deep module takes each effect as one step, `queueResult`, through the same `landing` and `ejection` as the full model, with the same loss and budgets. What the group steps add in between is read by no property: the groups themselves, and the evaluator wake of each group result. A wake changes nothing when no pass is already pending: Dispatch's records are then those of the last pass, which posted the verdicts a new pass would post. Only under the planted fault `window-dequeues` would that pass remove a queued request, which an entry's own pass reaches anyway.

A present post keeps its full copy of the facts. `current` compares them with the inputs, and a stale post's facts decide whether it becomes current again (a close and a reopen restore the facts), so a smaller record would change which posts the safety properties read.

## Properties and implementation boundary

All rows below are **design-only**: their binding Go test is **none** in this change. `TestVerdictAgreesWithTheModel` is the intended later binding for pure verdicts. `TestWindowSequenceAgreesWithTheModel` and `TestCapturedTraceIsAcceptedByTheModel` are the intended later bindings for action sequences and effects. Those tests are not supplied or claimed to pass here.

| Property and kind | Modeled observation | Production function or boundary | Assumptions |
| --- | --- | --- | --- |
| `entryRespectsCurrent` — hold | Sticky entry-time observation: a current passing posted verdict agrees with `evaluateHead` on the window's inputs | `Evaluate`; the merger's reading of the head's check run | Recorded facts equal the inputs; GitHub admission assumptions above |
| `holdersReady` — hold | Every named holder in every current post satisfies `ready` | `Ready`, `Evaluate` | Same complete facts and required-check set |
| `holdersHigher` — hold | Every named holder is strictly higher by `compareRank` than the rank the head is judged at: one of its top ready requests, or the member when none at the head is ready | `CompareRank`, `Evaluate` | Resolved priority and own-project board order are the inputs |
| `holdersConflict` — hold | Every named holder has the directional conflict edge | `Needed`, `Evaluate`, conflict-worker answer boundary | Worker answers are correct for the base and heads |
| `highestNeverHeld` — hold | A ready request with no strictly higher ready request is not held in its current member verdict | `Ready`, `CompareRank`, `Evaluate` | Ties across projects are not strict precedence |
| `windowNeverDequeues` — hold | No evaluation step removes a queue member, whatever exit cause it records | Evaluator posting boundary; queue entry/exit handling | GitHub and a person's removals remain external actions |
| `staleBecomesCurrent` — hold, temporal | The inputs eventually have a matching posted snapshot | Event intake, the reconcile passes and the evaluator | Finite environment and stated fairness |
| `holderEventuallyReleased` — hold, temporal | A later posted member no longer names holder 2 | `Ready`, `Evaluate`, evaluator and reconcile passes | Finite environment and stated fairness, including queue results |
| `readyReachesQueue` — hold, temporal | A request that stays ready and admissible cannot stay outside the queue forever | Merger's entry boundary | Finite environment and stated fairness |
| `topReachesQueue` — hold, temporal | The top ready request reaches the queue (R6, spec version 15) | `Evaluate` at a shared head; merger's entry boundary | Finite environment and stated fairness |
| `noRace` — violate | Entry is checked against the inputs regardless of the posted snapshot | Gap between evaluator posting and merger entry | The accepted stale-post race is permitted |
| `noRaceInOneTransition` — hold | No race within one transition: the race's minimality | Gap between evaluator posting and merger entry | A transition counter that saturates at 3 |
| `noRaceInTwoTransitions` — violate | A race within two transitions: the race's length is two | Gap between evaluator posting and merger entry | The same counter |
| `someEntered` — witness | An actual entry transition occurred | Merger's entry boundary | Same admission abstraction |
| `someHeld` — witness | An evaluator posted a held member | `Evaluate`, posting pass | Same rank, readiness, and conflict definitions |
| `someFreed` — witness | An evaluator ceased to name holders for a previously held member | `Evaluate`, posting pass | Same definitions and scheduled evaluation |
| `someLanded` — witness | A queue transition marked a request landed | External GitHub merge queue | A group may pass and merge |

### Record coverage and gaps

The modeled package is `packages/envoy/internal/dispatch/mergewindow`. The named Go interfaces below are the intended binding contract, not a claim that this change supplies that package.

- `DeliveryRank`: all comparison inputs are present. `Priority *int` is represented by assigned values plus sentinel 5; string board ranks are restricted to the finite ordered alphabet above. Parent inheritance and database resolution are outside the model: the input is already resolved.
- `PullRequest`: number, head, facts/checks head, head/base refs, draft, queue membership, approval commits, carried approvals, failed checks, stack membership/knowledge, rank, and unread facts are present. Reviewer identities and multiple equivalent approvals are projected to a set of approved commits. Required-check names are projected to one representative failure bit. Pending and completed-success results are indistinguishable to `Ready`; non-window requirements are assumed satisfied at queue admission. Stack membership is fixed to known/no stack in this change; the unread entries `stack` and `queue` are not modeled.
- `Snapshot`: one repository and default branch `main` are fixed. Base SHA is a symbolic version, pull requests are the map above, and merge groups are explicit external queue state. The 15-minute rule that makes the whole repository unread after failed reconciles (plan-window Decision 8), the actual required-check configuration, and repository discovery are not modeled.
- `ConflictKey` / `Answers`: base and directional head pairs are represented; `Below` is empty without stacks. Answers come from a finite catalog: initial directional edges, no edges, or every pair of distinct heads. A pushed new head changes only its incident edges. Computing these answers with Git, squash construction, conflicts with main, worker method versions, caches, and transport are gaps; the conflict worker's own tests must cover them.
- `PullRequestVerdict` / `Holder`: kind, request number, holder numbers, and unread reasons are represented. Layer numbers require stacks. File lists and rendered lines are not modeled.
- `HeadVerdict`: aggregation and passing/failing conclusion are modeled. `ConflictsWithBase` and `MergeGroup` success verdicts, titles, summaries, truncation, and GitHub check-run identifiers are gaps. A shared head keeps separate member numbers and can fail while one member is queued.
- `Needed`: relevant pairs are read from the abstract answer relation. Worker-query batching and evaluation order are not checked against the Go query planner.
- GitHub group results are chosen freely, not proved from CI execution. Batch timers, minimum group sizes, rebuilding optimizations, actual Git trees, GitHub's removal of a request that ceases to meet another requirement, and the special merge-group check run are gaps. The no-dequeue property proves only absence of a direct window removal, not absence of a removal performed by GitHub.
- Every connection to production is a gap until its Go binding test exists. Passing model checks do not prove that the evaluator runs, that the reconcile timer fires, or that the GitHub adapter refrains from a dequeue call.

Events and the reconcile are coarser than the code in these ways. Each names the property it weakens:

- **Delivery delay.** A delivered event is recorded in the step that makes it; its delay appears as the evaluator's lag. A reconcile read that began before a newer event's write is not modeled, so the code's guard against it (plan-window Decision 22, `updated_at`) is not checked. Weakens `staleBecomesCurrent`: it assumes a reconcile never undoes a newer event. No safety property reads a non-current post, so none is weakened.
- **One reconcile.** The window reconcile and the delivery head pass are one atomic action that reads every fact and clears every unread entry. In the code they run separately, the CI record can lag by several CI-reconcile passes, GitHub's search index can trail an approval, and Dispatch's 2-minute webhook redelivery sweep repairs some losses sooner. So the transient `factsHead != head` between the two passes is reached only by `readinessTest`, not by an action. Weakens `staleBecomesCurrent` and `holderEventuallyReleased`: they assume the reconcile eventually reads every fact.
- **A merge's events.** One loss drops all of a merge's events together: each landed request's close, the push to main and the dequeues. A single lost close beside a delivered push to main is not reached. Weakens no property: each is a lost event the reconcile repairs.
- **Answers at an old base.** After a lost push to main, the worker answers at the base Dispatch holds. For a head pushed meanwhile, the model keeps that old base's answers; the code's worker computes them. Answers are chosen freely anyway (the conflict-computation gap above), so no property is weakened beyond that gap.
- **The evaluator's own 5-minute pass** (plan-window:381) is the evaluation that each reconcile schedules, not a separate action.

`holderEventuallyReleased` and `topReachesQueue` failed in the full model through one route only: the shared-head deadlock of R6 before its decision. TLC found it on the model at `c5892825311d`: close 1, main moves so that every pair of distinct heads conflicts, 4 is pushed onto 2's head, reconcile, 3 moves into project A at board rank V, evaluate, then stutter for ever (210,360 distinct states). Head 2 then carried 2 (Free) and 4 (held by 3), so it failed and 2 could not enter, while 2 held 3. A holder that stops being ready and becomes ready again is not such a route: TLC holds `holderEventuallyReleased` over 476,957 states when request 2's approval is dismissed and given again, because the ready holder enters and lands. Under R6 as decided, the head is judged at 2's rank, so 2 enters; `sharedHeadTopEntersTest` replays the trace, and `sharedHeadOldRuleDeadlocksTest` and the planted fault `shared-head-per-member` show that the old rule deadlocks.

## Interface to a larger system model

Consumed observations are issue identity and resolved rank, pull-request identity and head, approval/check facts at heads, conflict answers at a base, and queue events. An approval can be at an older head; head-scoped facts can be unread; a GitHub event can be delayed, or lost until the reconcile reads GitHub. Rank and issue links are Dispatch's own records. Environment actions may occur in any enabled order. Cached input snapshots and overlapping/reordered posting passes are outside this atomic evaluator boundary.

Emitted observations are one posted verdict per head, with each member's number, kind, holders and unread reasons. The merger can enter a request on a passing **posted** verdict before it is recomputed. The window emits no removal. GitHub emits group creation, group results, and queue exits with causes. Under weak fairness, lag is finite but unbounded in steps; without it, the model permits indefinite lag.

The shared identities with a workflow model are the issue key, pull-request number, and pull-request head. A system projection keeps `state.facts.prs[n].rank.issueKey`, `state.facts.prs[n].head`, queue membership, `state.recorded` and `state.posted[head]` including its member-number map and observed facts. It must not replace the head-keyed map with one verdict per request, discard unread-vs-absent, merge Dispatch's records into the inputs, or reinterpret a stale pass as a current judgment. `entered`, `wasHeld`, `freed`, `landed`, and the sticky safety flags are test observations, not emitted production fields. The enclosing system model is not defined here.

## How the pipeline runs this model

The manifest entry at the end of this document follows the pipeline's format (`tests/models/README.md` on `legion/INFRA-6551`). The pipeline runs each property with its own flag: `--invariant` for a `hold` or `violate` state property, `--temporal` for a `temporal` one, and `--observation` for a `witness`, which must be reached. Its exhaustive stage checks the `hold` invariants together in one TLC run.

- `quint.main` is `merge_window_checks.qnt`, module `merge_window_checks`: TLC's five fixtures. The exhaustive stage runs every property there, at both depths.
- The simulate stage overrides the module to `merge_window_full`: the full model with a transition counter. It samples every property that is not temporal.
- A fault counts as caught only when its run refutes the property it names. In a `--depth ci` run, the four safety faults are caught in the simulate stage, and `own-push-only` and `shared-head-per-member`, which name temporal properties, in the exhaustive stage. The build Job's `--stage exhaustive` runs all six in TLC, and each is caught on the fixtures.
- `merge_window_deep` is not in the manifest: no run of its exhaustive check has finished (below). Its runs, the inductive invariants and the bounded-environment runs are build Jobs outside the pipeline, recorded below.

## What each kind of run proves

| Kind of run | Instance | What it proves | What it leaves open |
| --- | --- | --- | --- |
| Simulator, the pipeline's `simulate` stage | Full model: requests 1 to 4, heads 1 to 8, every R5 action | Each non-temporal property on 10,000 sampled behaviors of at most 30 transitions (`ci`); each of the four safety faults is caught | States the samples miss; no temporal property |
| TLC, the pipeline's exhaustive stage | `merge_window_checks`: five fixed starts on four requests, one environment action each | Every property, the temporal ones under their fairness, in every reachable state of those five slices; all six faults caught | The other environment actions |
| TLC, `merge_window_deep` | Requests 1, 2 and 4, every R5 action | Each violation, observation and fault counterexample it finds is a real behavior of the full environment | The hold properties: the one run of them was stopped at 30 minutes with no result (below) |
| Apalache, inductive invariant of `merge_window_deep` | Requests 1, 2 and 4, every R5 action, every state of the types, at any distance from the start | That the start state meets the invariant, and that every state of the types meeting it meets the six safety properties. So the decided rule's verdicts for any facts of the types meet the four holder properties against those facts | That a step keeps the invariant: no result (below). So no claim about reachable states follows yet |
| TLC, `merge_window_deep` with `stepWithin(K)` | Requests 1, 2 and 4, every R5 action available, at most K environment events per behavior | At K = 1, the four temporal properties under their fairness in every reachable state, one combined run | Behaviors with more than one environment event; K = 2 was still growing when stopped at 60 minutes |
| TLC, `race_bounds` | Full model, every behavior of at most 1, 2 or 3 transitions | The race's length (none in one transition, one in two) and the six safety properties to depth 3 | Deeper behaviors |

**The remaining gap, in plain words.** No run so far shows that the six safety properties hold in every reachable state of the full environment. TLC has not listed those states: in a 30-minute run it found 189 million and was still at depth 9. Apalache proved that the start meets the inductive invariant and that the invariant gives the six properties, but has not yet shown that a step keeps the invariant; until it does, the safety properties of the full environment rest on the simulator's samples, the depth-3 run of `race_bounds` and the fixtures. The temporal properties are checked in the full environment only with at most one environment event per behavior. All six planted faults are caught by the pipeline's fixtures at both depths and by TLC in the deep module; `shared-head-per-member` only with at most three environment events, since its run with every R5 action at its bound gave no result. None of this changes a property: each is the one the spec states, and what is missing is proof work, listed under "Apalache, the inductive invariant".

## Commands and measured results

Every result in this section was measured on 2026-11-29 at the commits it names, in cybermonklabs/legion: the model at `de319dc8217` (its later commits change only `merge_window_deep.qnt`), the bounded steps at `1e7b3703c13` and `f8384033573`, the inductive invariants at the commits their table names, and the pipeline of `legion/INFRA-6551` at `c159825d070`, the commit with the per-depth TLC time bound, or at `0c9f935f55d` where a row says so. TLC, the pipeline and the longer Apalache checks ran in Kubernetes build Jobs with `runs/`; the shorter Apalache checks ran on the development box, one solver thread each. Seconds are wall-clock seconds of the whole check.

### The pipeline

In build Jobs (`build-nosandbox`), with this directory at `68d4f3c02c5` and its manifest entry added to a checkout of the pipeline at `c159825d070` (`runs/run-pipeline.sh`):

- `python3 tests/models/models.py validate` printed `manifest: valid (3 models)`. The `deep` depth counts 18 TLC runs for this model (the combined hold run, 4 temporal properties, 5 controls, 2 violations, 4 witnesses and the 2 temporal faults, which `simulate` does not run), so its `timeout` of 600 seconds takes 10,800 of the 15,600 seconds that the airlock and the fixture leave; as a control, a `timeout` of 900 seconds was refused (`TLC and fuzz total 21600.0s exceeds the 350-minute job limit (21000s)`). `models.py job merge-window --depth deep --stage exhaustive` sets `activeDeadlineSeconds` to 15,000 (1,800 plus 22 runs of 600).
- `python3 tests/models/models.py run merge-window --depth ci` (every stage, 5 CPU) exited 0 after 1,319 seconds, printing `All selected checks passed.`
- `python3 tests/models/models.py run merge-window --depth deep --stage exhaustive`, the build Job's command (9 CPU, 8 workers), exited 0 after 987 seconds: all 22 properties passed and all six faults were caught in TLC, each run within its 600-second bound.
- With the pipeline at `0c9f935f55d`, the same two commands at `ci` exited 0 after 1,335 and 1,154 seconds: every stage passed for every property, the four safety faults were caught in `simulate`, and all six faults were caught in TLC.

TLC's own counts for the fixtures, with the pipeline's flags at the `ci` setting (4 workers, 4 GiB):

| Check | Result | Distinct states | Seconds |
| --- | --- | --- | --- |
| The six safety properties and `noRaceInOneTransition`, one run | Hold | 243,212 | 79 |
| `staleBecomesCurrent` | Holds | 243,212 | 219 |
| `holderEventuallyReleased` | Holds | 243,212 | 173 |
| `readyReachesQueue` | Holds | 243,212 | 327 |
| `topReachesQueue` | Holds | 243,212 | 335 |

### Definition controls

Measured at `bce832156ee`; the definitions and tests they patch are unchanged since. Each control applies one patch to a private copy of `merge_window.qnt` and runs `quint test merge_window_test.qnt --seed=6540 --match=TEST`; each made its test fail, and the unchanged module passes all 23 tests.

| Control | Result |
| --- | --- |
| Cross-project board ranks comparable (`rankTest`) | Test fails |
| An approval at any head is ready (`readinessTest`) | Test fails |
| A failed required check ignored (`readinessTest`) | Test fails |
| Queued readiness ignored (`readinessTest`) | Test fails |
| Unread checks count with no approval at the head (`unreadTest`, `readinessTest`) | Both tests fail |
| A failure at an older checks head counts (`readinessTest`) | Test fails |
| A lost event is recorded anyway (`lostEventNeedsReconcileTest`) | Test fails |
| A failed conflict answer is never asked again (`failedConflictReadTest`) | Test fails |
| `MERGE_LIMIT = 3` (`mergeLimitTest`) | Test fails |
| The catalog lets a commit conflict with itself (`catalogHasNoSelfConflictTest`) | Test fails |
| The shared-head rule before the decision (`sharedHeadTopEntersTest`, `sharedHeadTest`) | A test fails |

The saved race (`traces/accepted-race.itf.json`, `quint run merge_window_checks.qnt --main merge_window_full --backend=rust --n-threads=1 --seed=6540 --max-samples=10000 --max-steps=2 --mbt --invariant=noRace`): request 1 enters and its `enqueued` event is lost, so Dispatch's records lack it and the verdict posted for request 2 stays Free; request 2 then enters on that post while request 1 is queued, ready and above it on GitHub. `raceEntry` becomes true while `badEntry` stays false: no current-post safety property was replaced to accommodate the race.

### TLC, the deep module

`merge_window_deep` with the pipeline's flags (`quint verify merge_window_deep.qnt --main merge_window_deep --backend=tlc`). The hold run had 90 workers and a 256 GiB heap on 96 cores (`build-nosandbox`, n4d-highmem-96; on-demand c4d shapes of 64 and 96 cores were refused for GCE quota); the others had 30 workers on 32 cores.

The six safety properties and `noRaceInOneTransition`, one run, **no result**: stopped after 30 minutes, still at breadth-first depth 9 of behaviors that run to about 40 transitions.

| Minutes | Distinct states | Left on the queue | Distinct states per minute |
| --- | --- | --- | --- |
| 4 | 27,329,442 | 25,773,457 | 6,612,309 |
| 9 | 60,432,598 | 56,456,482 | 6,750,202 |
| 14 | 93,299,627 | 87,072,533 | 6,528,702 |
| 19 | 126,998,701 | 118,516,435 | 6,708,410 |
| 24 | 157,946,954 | 146,790,624 | 6,203,361 |
| 29 | 188,950,837 | 174,984,877 | 6,035,817 |

The queue grew almost as fast as the states found, so the run was far from its end: a depth-bounded count on the development box found more than 10 million states within four transitions. From this growth, one exhaustive run of the full environment would not finish within the deep job's 350 minutes on this machine; that is an extrapolation, not a run to the bound. Grouping the pipeline's runs would not change it, since each run explores the same states. The temporal hold properties explore the same states and also check liveness, so they were not run on the full environment.

| Check | Result | Distinct states | Seconds |
| --- | --- | --- | --- |
| `staleWithoutEvaluator` (control) | Violated: temporal counterexample | 3,242,215 | 381 |
| `staleWithoutReconcile` (control) | Violated: temporal counterexample | 1,539,775 | 198 |
| `holderWithoutEvaluator` (control) | Violated: temporal counterexample | 3,617,527 | 316 |
| `readyWithoutMerger` (control) | Violated: temporal counterexample | 771,056 | 76 |
| `topWithoutMerger` (control) | Violated: temporal counterexample | 651,106 | 77 |
| `noRace` | Violated | 14,725 | 9 |
| `noRaceInTwoTransitions` | Violated | 15,255 | 8 |
| `someEntered`, `someHeld`, `someFreed`, `someLanded` | Each observed | 3,166; 3,186; 5,065,556; 210,282 | 8, 9, 76, 11 |

### Apalache, the inductive invariant

`merge_window_deep` carries an inductive invariant of the six safety properties, `inductiveInvariant`. It is the conjunction of these lemmas, each in `merge_window_deep.qnt`:

- **Typing** (`prTyped`, `factsTyped`, `bookkeepingTyped`): every field of GitHub's facts and of Dispatch's records ranges over the values the model writes, and the fields no action writes keep their start; the counters are 0 or 1.
- **One pass** (`postsOfOnePass`): the posts are what `postAll` makes of one evaluator pass's facts, the facts of any present post, or all absent. So a current post shows the verdict that the definitions give for the current facts.
- **Queue** (`queueConsistent`): the queue holds distinct requests, exactly those GitHub marks queued, and the deep module builds no group.
- **No bad step yet**: `badEntry` and `badWindowExit` are false.

`quint verify --inductive-invariant` uses one predicate both as Apalache's start and as the invariant to check, and Apalache can start from a predicate only by picking each variable from a set it does not list; Quint has no set of records, and Apalache expands a set of maps that it must check membership in ("Trying to expand a set of functions. This will blow up the solver."). So the three obligations of an inductive invariant run as three `quint verify` checks, with `inductiveInit` as the start of the last two: it picks every field from a map, subset or integer set, builds the posts with `postAll`, and keeps the typed states, which are exactly the states of the invariant.

```sh
export JVM_ARGS=-Xmx200g      # Apalache's default 4 GiB heap runs out
quint verify merge_window_deep.qnt --main merge_window_deep --init=init --max-steps=0 --invariant=inductiveInvariant
quint verify merge_window_deep.qnt --main merge_window_deep --init=inductiveInit --step=step --max-steps=1 --invariant=inductiveInvariant
quint verify merge_window_deep.qnt --main merge_window_deep --init=inductiveInit --max-steps=0 \
  --invariants entryRespectsCurrent holdersReady holdersHigher holdersConflict highestNeverHeld windowNeverDequeues
```

The step obligation is also split into the step's six parts (`stepEnvironment`, `stepEvaluate`, `stepReconcile`, `stepEnter`, `stepQueue`, `stepStutter`; `step` is their union), each checked with `--step=<part>`.

A second inductive invariant, `holdersInvariant`, covers the four holder properties and `windowNeverDequeues` without the posts lemma: each present post's verdict meets those properties against the facts it was computed from (`verdictSound`, `postsSound`), with the typing, queue and `badWindowExit` lemmas. It never recomputes a verdict. Its start, `holdersInit`, picks each post's facts and verdict freely and keeps the sound ones. It leaves `badEntry` free, so it says nothing about `entryRespectsCurrent`.

Results, with Apalache 0.62.4 from the pipeline's pinned tools, one solver thread, at the model's commits `68d4f3c02c5` (`inductiveInvariant`: its two first obligations, the full step and the control), `a1a1b132dc8` (its six parts) and `4da46b98f0b` (`holdersInvariant`). "No result" means Apalache gave no answer; it is neither a proof nor a counterexample:

| Obligation | Where, heap | Result | Wall time |
| --- | --- | --- | --- |
| `init` meets `inductiveInvariant` | development box, 40 GiB | **Holds** | 201 s |
| `inductiveInvariant` implies the six safety properties (`--init=inductiveInit --max-steps=0 --invariants …`) | development box, 60 GiB | **Holds**; `holdersHigher` took 604 s of it | 1,096 s |
| `step` keeps `inductiveInvariant` | build Job, 200 GiB | **No result at the 4-hour bound**: its last line, conjunct 58 holds, came 53 s after the start; it never reached the step | 4 h (14,400 s) |
| Each of the six parts keeps `inductiveInvariant` | six build Jobs, 200 GiB | **No result**: stopped after 2 h 15 min; each had printed its last line within 75 s of the start | 2 h 15 min each |
| Control: `step` with the fault `approval-only` | build Job, 200 GiB | **No result**: stopped after 2 h 36 min, at the same point | 2 h 36 min |
| `init` meets `holdersInvariant`, then it implies the five properties | build Job, 200 GiB | **No result**: stopped after 1 h 54 min, still checking the concrete start state (its last line, conjunct 0 holds, came at 54 min) | 1 h 54 min |
| Each of the six parts keeps `holdersInvariant` | six build Jobs, 200 GiB | **No result**: stopped after 1 h 51 min to 1 h 54 min, still checking the start state; conjunct 57 held between 66 and 101 minutes in | 1 h 51 to 1 h 54 min each |

**Where each run stops.** Apalache checks the invariant in the start state before it takes the step, one conjunct at a time ("State 0: state invariant N holds"). Every step check above stopped printing during that start-state check, never reaching the step. For `inductiveInvariant`, whose 63 conjuncts are numbered 0 to 62, it stopped after conjunct 58. In the `init` check, which uses the same invariant on the one concrete start state, every conjunct took under 0.2 s except conjunct 59 (137 s) and conjunct 60 (2.8 s). By that cost and its place at the end, conjunct 59 is the posts lemma's comparison of the posts with `postAll` of the pass's facts. [Inference: Apalache does not print a conjunct's name.] Checking it on a symbolic state means relating two separate encodings of `evaluateHead` on equal facts, and that check gave no answer in any run.

**The proof work that remains**, with the statement unchanged:

1. The step obligation of `inductiveInvariant`, for each of the six parts. No part has reached its step. The blocking sub-obligation is the one just named: relating two encodings of `evaluateHead` on equal facts. It arises three times: checking the posts lemma on a symbolic state, `stepEnter` (`badEntry` compares the post's verdict with `evaluateHead` of the current facts), and `stepEvaluate` (the posts lemma in the next state).
2. The same for `holdersInvariant`, whose start-state check of `verdictSound` also gave no answer, and the control run with a planted fault, which must give a counterexample before a pass of the step obligation counts.
3. Representations not tried yet, each a change to the proof, not to the statement: a ghost variable in the deep module holding the last pass's facts, so the posts lemma compares with one named value; stating the step obligation per head and per request, so each check holds one `evaluateHead`; and proving the step obligations outside Apalache, in Lean, from the same definitions. Veil, which reads Quint, refused this model's folds on its earlier version ("Files and tools").

### TLC, a bounded environment

`stepWithin(K)` is the deep module's step with at most K environment events per behavior (each R5 action, a group's failure or time-out among them; the loss is not an event of its own). The four temporal hold properties run together in one TLC run: `quint verify merge_window_deep.qnt --main merge_window_deep --backend=tlc --step=stepWithinK --temporal=staleBecomesCurrent,holderEventuallyReleased,readyReachesQueue,topReachesQueue`. Both runs had 90 workers and a 256 GiB heap on 96 cores of the `build` class (gVisor, Spot), since on-demand 96-core shapes were refused for GCE quota; TLC's liveness checks kept it to about 7 to 13 busy cores. The bound was 300 minutes.

| K | Result | Distinct states | Depth | Minutes |
| --- | --- | --- | --- | --- |
| 1 | All four hold | 3,540,046 (28,320,368 nodes with the 8 branches of the properties' tableau) | 15 | 47.9 |
| 2 | **No result**: stopped after 60 minutes, at depth 9, still growing | 7,529,502 at minute 55, 5,670,930 left on the queue | 9 | 60 |

K = 2 grew at about 0.2 million distinct states a minute, with the queue at three quarters of the states found: 1.98 million at minute 15, 4.25 million at minute 30, 6.52 million at minute 50 and 7.53 million at minute 55. Its periodic liveness check had reached 61,418,000 nodes and took longer each time; K = 1's last check, on 28 million nodes, took 7 minutes on its own. It was stopped at 60 minutes, so that it does not finish within 300 minutes is an extrapolation from this growth, not a run to the bound: K = 1 is the largest K measured to finish.

### TLC, other runs outside the manifest

With the pipeline's flags at the `ci` setting (4 workers, 4 GiB):

| Check | TLC result | Distinct states | Seconds |
| --- | --- | --- | --- |
| `noRace`, full model, depth at most 1 (`race_bounds.qnt`, `depthOne`) | No violation | 308 | 7 |
| `noRace`, full model, depth at most 2 (`depthTwo`) | Counterexample of two transitions | 2,193 | 8 |
| Six safety properties, full model, every behavior of at most 3 transitions (`depthThree`) | No violation | 2,604,608 | 345 |
| `failed-holder` fixture of `temporal_scenarios.qnt`, all three temporal properties in one run | Hold | 1,281 | 10 |
| `queue-only` fixture of `temporal_scenarios.qnt`, all three temporal properties in one run | Hold | 12,232 | 32 |

## Planted faults

Each patch in `faults/` is a repository-root `-p1` diff: run `git apply -p1 tests/models/merge-window/faults/NAME.patch` in a scratch copy of the repository. All six apply with zero fuzz and change only line 308 of `merge_window.qnt`, the `evaluate` call, which every module runs. Do not patch a property definition.

| Patch | Named property | The pipeline at `ci` | TLC, `merge_window_deep` (30 workers) |
| --- | --- | --- | --- |
| `own-push-only.patch` | `staleBecomesCurrent` | Caught in `exhaustive` (fixtures) | Caught: temporal counterexample, 2,681,317 states, 321 s |
| `approval-only.patch` | `holdersReady` | Caught in `simulate`; caught in TLC by the build Job's command | Caught, 82,607 states, 9 s |
| `window-dequeues.patch` | `windowNeverDequeues` | Caught in `simulate`; caught in TLC by the build Job's command | Caught, 209,559 states, 12 s |
| `unread-as-none.patch` | `entryRespectsCurrent` | Caught in `simulate`; caught in TLC by the build Job's command | Caught, 2,037,536 states, 29 s |
| `ignore-conflicts.patch` | `holdersConflict` | Caught in `simulate`; caught in TLC by the build Job's command | Caught, 18,672 states, 9 s |
| `shared-head-per-member.patch` | `topReachesQueue` | Caught in `exhaustive` (fixtures) | With `stepWithin3` (at most 3 environment events, at `4da46b98f0b`): caught, temporal counterexample of 6 states and a stutter, 19,439,394 states, 4,006 s. With every R5 action at its bound: no result at the 3,600-s bound (21.2 million states); with `stepWithin4`: no result at the 7,200-s bound (37,380,376 states, still at depth 7) |

The simulator cannot check a temporal property, so `merge_window_deep` also names a state observation, `stuckTop`: a top ready request is outside the queue and evaluate, reconcile, every entry and the queue are all disabled. The behavior that stutters there is fair and violates `topReachesQueue`. With `shared-head-per-member`, `quint run merge_window_deep.qnt --main merge_window_deep --backend=rust --n-threads=8 --seed=6540 --max-samples=200000 --max-steps=14 --step=stepWithin3 --invariant=noStuckTop` found such a state in 21 s (main moves so that every pair of distinct heads conflicts, 1 is approved, 1 is pushed onto 4's head carrying its approval, reconcile, evaluate). The unfaulted model gave no violation in the same search (210 s), nor with `stepWithin4` (203 s).

The pipeline checks only the property a fault names. To know what else each fault breaks, every safety property and `noRaceInOneTransition` was sampled against each fault on the full model, and the temporal properties it does not name were checked in TLC, at `bce832156ee`. These co-violations follow from the same fault, and they are not the pipeline's checks:

| Patch | Also violates (tool, seconds) | Reason | Holds (tool) |
| --- | --- | --- | --- |
| `own-push-only.patch` | `holderEventuallyReleased` (TLC, fixtures, 18.599); `topReachesQueue` (TLC, fixtures, 18.466) | With no reevaluation, an obsolete holder stays posted, and the top request's post never turns to a pass | All six safety properties and `noRaceInOneTransition` (simulator); `readyReachesQueue` (TLC, fixtures, 32.897) |
| `approval-only.patch` | `highestNeverHeld` (simulator, 4.621); `holdersHigher` (simulator, 21.332); `holderEventuallyReleased` (TLC, `failed-holder`, 12.018) | A non-ready approved request can hold the highest-ranked ready request; reading a request whose required check failed as ready, it judges a shared head at that request's rank and names a holder that does not outrank the member it holds; a holder whose required check failed while its approval stays is named for ever | `entryRespectsCurrent`, `holdersConflict`, `windowNeverDequeues`, `noRaceInOneTransition` (simulator); `staleBecomesCurrent`, `readyReachesQueue` (TLC, `failed-holder`) |
| `window-dequeues.patch` | `holderEventuallyReleased` (TLC, `queue-only`, 22.678); `staleBecomesCurrent` (TLC, `queue-only`, 15.643) | Removing and readmitting a queue-only-ready holder can keep its held verdict for ever; alternating queued subsets at evaluation can keep every posted snapshot stale | The other five safety properties and `noRaceInOneTransition` (simulator); `readyReachesQueue` (TLC, `queue-only`, 74.410) |
| `unread-as-none.patch` | `holdersHigher` (simulator, 4.619); `highestNeverHeld` (simulator, 6.360) | Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request | `holdersReady`, `holdersConflict`, `windowNeverDequeues`, `noRaceInOneTransition` (simulator) |
| `ignore-conflicts.patch` | none | — | The other five safety properties and `noRaceInOneTransition` (simulator) |
| `shared-head-per-member.patch` | `holdersHigher` (simulator, 4.561) | Each request at a shared head keeps its own verdict, so a request below the top is held by one that does not outrank the top | The other five safety properties and `noRaceInOneTransition` (simulator) |

`holdersHigher` first required a holder to outrank every top request at a head. With two tied top requests that are each held by a different holder, that form fails without any fault, and the ignore-conflicts sweep found such a state (13.550 s). The property now asks that a holder outrank one of the top requests (each top request is held, each by a holder above it), and the same run then holds (32.983 s). The simulator's "no violation" rows are sampled evidence, not a proof that a fault has no other effect in the full model.

## Manifest entry

This is the entry for `tests/models/manifest.json`, in the pipeline's format. It moves into that file once dispatch://INFRA-6551 is on `main`. Its `code` is empty because the window's package, `packages/envoy/internal/dispatch/mergewindow`, does not exist yet, and the pipeline refuses a path that does not exist. Whichever of cybermonklabs/legion#6267, which creates that package, and this model's pull request lands second adds `packages/envoy/internal/dispatch/mergewindow` to `code` and runs `validate`; until then a change to the window's code does not select this model. `go_tests` stays empty until the conformance tests exist.

```json
{
  "id": "merge-window",
  "kind": "quint",
  "dir": "tests/models/merge-window",
  "code": [],
  "quint": {"main": "merge_window_checks.qnt", "module": "merge_window_checks", "tests": ["merge_window_test.qnt"]},
  "properties": [
    {"name": "entryRespectsCurrent", "kind": "hold"},
    {"name": "holdersReady", "kind": "hold"},
    {"name": "holdersHigher", "kind": "hold"},
    {"name": "holdersConflict", "kind": "hold"},
    {"name": "highestNeverHeld", "kind": "hold"},
    {"name": "windowNeverDequeues", "kind": "hold"},
    {"name": "staleBecomesCurrent", "kind": "hold", "temporal": true},
    {"name": "holderEventuallyReleased", "kind": "hold", "temporal": true},
    {"name": "readyReachesQueue", "kind": "hold", "temporal": true},
    {"name": "topReachesQueue", "kind": "hold", "temporal": true},
    {"name": "staleWithoutEvaluator", "kind": "violate", "temporal": true},
    {"name": "staleWithoutReconcile", "kind": "violate", "temporal": true},
    {"name": "holderWithoutEvaluator", "kind": "violate", "temporal": true},
    {"name": "readyWithoutMerger", "kind": "violate", "temporal": true},
    {"name": "topWithoutMerger", "kind": "violate", "temporal": true},
    {"name": "noRace", "kind": "violate"},
    {"name": "noRaceInOneTransition", "kind": "hold"},
    {"name": "noRaceInTwoTransitions", "kind": "violate"},
    {"name": "someEntered", "kind": "witness"},
    {"name": "someHeld", "kind": "witness"},
    {"name": "someFreed", "kind": "witness"},
    {"name": "someLanded", "kind": "witness"}
  ],
  "go_tests": [],
  "faults": [
    {"name": "own-push-only", "patch": "tests/models/merge-window/faults/own-push-only.patch", "violates": "staleBecomesCurrent"},
    {"name": "approval-only", "patch": "tests/models/merge-window/faults/approval-only.patch", "violates": "holdersReady"},
    {"name": "window-dequeues", "patch": "tests/models/merge-window/faults/window-dequeues.patch", "violates": "windowNeverDequeues"},
    {"name": "unread-as-none", "patch": "tests/models/merge-window/faults/unread-as-none.patch", "violates": "entryRespectsCurrent"},
    {"name": "ignore-conflicts", "patch": "tests/models/merge-window/faults/ignore-conflicts.patch", "violates": "holdersConflict"},
    {"name": "shared-head-per-member", "patch": "tests/models/merge-window/faults/shared-head-per-member.patch", "violates": "topReachesQueue"}
  ],
  "depths": {
    "ci": {
      "simulate": {"seed": "6540", "samples": 10000, "steps": 30, "main": "merge_window_checks.qnt", "module": "merge_window_full"},
      "exhaustive": {"workers": 4, "heap": "4G"}
    },
    "deep": {
      "simulate": {"seed": "6540", "samples": 50000, "steps": 30, "main": "merge_window_checks.qnt", "module": "merge_window_full"},
      "exhaustive": {"workers": 8, "heap": "8G", "timeout": "600s"}
    }
  },
  "inputs": []
}
```
