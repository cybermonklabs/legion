# Merge-window model

This Quint model separates the rule for a merge-window verdict from the evaluator that posts it. The evaluator computes from the facts Dispatch has recorded, which can lack a lost GitHub event, and a posted verdict can be stale. Safety is checked against **every current posted verdict**: a post whose recorded facts equal the window's inputs as they are. The accepted race deliberately ignores that observation boundary.

This is a design model, not a proof of the Go implementation. No property has a binding Go test in this change. Stacks, verdict replay against Go, and sequence conformance are separate changes. The models pipeline (dispatch://INFRA-6551) is not on `main` yet, so its manifest entry for this model is the fenced block at the end of this document, in the pipeline's manifest format.

A model comment `plan-window:N` cites line N of dispatch://INFRA-6534/artifact/plan-window-md at version 6, the window plan whose rule the model follows.

## Files and tools

- `merge_window.qnt`: records, pure definitions, environment and system actions, properties, and fairness controls. Its `init` and `step` are the full model.
- `merge_window_checks.qnt`: the pipeline's two modules. `merge_window_full` is the full model with a transition counter, which the simulator samples. `merge_window_checks` is TLC's: five fixed starting states chosen at init, each with one environment action, one for each property or planted fault the others cannot reach. Each module names the properties of `merge_window.qnt`, so both tools check one text, and each adds the race's two length bounds.
- `merge_window_test.qnt`: 23 executable cases for rank, readiness, unread facts, shared heads (including the deadlock trace under the old and the decided rule), the conflict catalog, a lost event and its reconcile, a failed conflict read, admission, the build and merge limits, and all modeled queue-exit causes.
- `faults/`: six planted faults, each a repository-root `-p1` diff that changes only the evaluator's call. Definitions used by the properties do not change. Five are the spec's (R4); `shared-head-per-member` restores the shared-head rule from before the decision, as the control that must deadlock.
- `race_bounds.qnt`: bounds **all** transitions of the full model: the race's minimality there, and a bounded exhaustive check of the safety properties. Its terminal state stutters. It is not in the manifest, because the pipeline checks every property in one exhaustive module.
- `temporal_scenarios.qnt`: two four-request fixtures that show the temporal co-violations of the approval-only and window-dequeues faults. They are not in the manifest.
- `traces/accepted-race.itf.json`: a two-transition race in Informal Trace Format (ITF), with the simulator's action names and nondeterministic choices.

The tools are Quint **0.35.0**, its Rust evaluator **v0.8.0**, and TLC as Quint's TLC backend runs it: `tlc2.TLC` from the `apalache.jar` of Apalache **0.62.4**. Quint 0.35.0 names that release itself (`DEFAULT_APALACHE_VERSION_TAG = '0.62.4'`, `dist/src/apalache.js`), and `findApalacheJar` (`dist/src/tlc.js`) reads `QUINT_HOME/apalache-dist-0.62.4/apalache/lib/apalache.jar`. Quint downloads both the evaluator and Apalache with no checksum, so both were placed in advance after a checksum:

| Archive | SHA-256 | Placed at |
| --- | --- | --- |
| `quint_evaluator-x86_64-unknown-linux-gnu.tar.gz` | `774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51` | `QUINT_HOME/rust-evaluator-v0.8.0/` |
| `apalache.tgz` of Apalache v0.62.4 (GitHub's release-asset digest) | `8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2` | `QUINT_HOME/apalache-dist-0.62.4/` |

The TLC runs below used the Temurin 25.0.5 JDK already installed on the development box, put on `PATH` for each command alone. Each TLC run had TLC's heap capped by `--tlc-config` and a wall-clock limit of 1,200 seconds; a run the limit stops has no result and is never a pass. The pipeline pins its own JDK.

```sh
scratch=$(mktemp -d)
npm install --prefix "$scratch/quint" @informalsystems/quint@0.35.0
export PATH="$scratch/quint/node_modules/.bin:$PATH" QUINT_HOME="$scratch/home"
mkdir -p "$QUINT_HOME/rust-evaluator-v0.8.0" "$QUINT_HOME/apalache-dist-0.62.4"
# After `sha256sum -c` of each archive against the table above:
tar -xzf quint_evaluator-x86_64-unknown-linux-gnu.tar.gz -C "$QUINT_HOME/rust-evaluator-v0.8.0"
tar -xzf apalache.tgz -C "$QUINT_HOME/apalache-dist-0.62.4"
```

Veil is not a backend of the models pipeline (dispatch://INFRA-6551/spec, Decisions). No result in this document comes from Veil, and Veil was not run on this version of the model. Its two gaps, measured on the previous version, stay recorded as Veil's own: its symbolic mode refused the model (`an uncertified fold dependency exists is not supported`), and Quint 0.35.0's collector for Veil output (`dist/src/veil.js`) cut a long native counterexample into a run with no result.

All commands below run from this directory. Use `--n-threads=1` on the simulator: the default used every visible processor on the measured host and was slower for this model. Quint's TLC backend leaves Apalache's translation in `_apalache-out/` here; it is output, so delete it and never commit it.

## State and definitions

`Facts.prs` has four numbered pull requests. `DeliveryRank` keeps known/unread, issue presence, issue key, project, resolved priority, and the issue's own board rank. `compareRank` orders assigned priority first, uses board rank only within one project, treats equal priority across projects as equal, and puts an issue without priority above a request without an issue. The integer 5 represents an unassigned priority, not an additional assigned priority. The finite strings keep byte order, including `B` before `a`.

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

The unrestricted initial state has four open subjects, two initially ready, two projects, distinct heads, and a directional conflict relation. This is one explicitly chosen finite initial configuration, not enumeration of every possible initial configuration.

| State | Bound |
| --- | --- |
| Pull requests | 1, 2, 3, 4 |
| Assigned priorities | 0, 1; unassigned is encoded as 5 |
| Projects | `A`, `B` |
| Board ranks | `B`, `U`, `V`, `a` |
| Heads | 1 through 8; sharing a head is allowed |
| Main/base versions | Initial 0, at most five advances: one external advance and at most four queue merges |
| Required checks | One representative check, `ci-ok`; `merge-window` and optional checks do not count as failed required checks |
| Concurrent built groups / requests merged at once | 3 / 2 |
| Push; approval; dismissal; check result; rank change; issue-link change; close; reopen; failed read; person's removal; external main advance | Each at most once per behavior, across all requests |
| Lost event | At most one per behavior, on any GitHub event: a review, a settlement, a push, a close, a reopen, a push to main, an entry, a landing, an ejection or a person's removal |
| Passed group results | Not counted. A built group passes at most once, and groups are built again only after a queue change (an entry, a landing, an ejection, a push, a close or a person's removal), of which a behavior has finitely many |
| Failed / timed-out group results | At most one of each per behavior |
| All environment actions together | At most 14 per behavior, the sum of the per-kind bounds |

System actions do not spend the environment budget, except that a lost event on a queue move spends the one loss. Queue-result counters are separate from pushes and check results. A stutter is always available, including after all finite work is exhausted; termination of the bounded environment is not reported as a deadlock.

Two parts of the state are kept lean so that TLC can enumerate it, neither of which a property reads. A post for a head with no subject is stored in one canonical form, since every reader asks `present` first; before, each pass left a different copy of the facts there. Passed group results carry no counter; before, a counter up to 64 told apart states that were otherwise the same. The earlier total counter `envCount` is gone too: it was the sum of the per-kind counters.

The temporal properties assume weak fairness of the parameterless actions directly listed by `step`:

- `evaluate`: a continuously pending pass eventually runs.
- `reconcile`: a continuously needed read of GitHub eventually happens.
- `enter1`, `enter2`, `enter3`, `enter4`: a continuously admissible request eventually enters. Each chooses inside whether its `enqueued` event is delivered.
- `build`, `resolveGroup`, `mergeGroup`, `ejectGroup`: continuously enabled queue work eventually happens. Fairness includes obtaining a group result, not only processing a result already received.

These assumptions permit arbitrary finite lag; there is no wall-clock deadline. Without the corresponding fairness, lag may be infinite. The environment bounds prevent perpetual pushes or readiness changes from being mistaken for a failure of the window's progress rule. Each property is written `fairness implies property`, the form Quint's TLC backend checks as a TLC `PROPERTY`.

| Temporal property | Removed fairness in its negative control |
| --- | --- |
| `staleBecomesCurrent` | `staleWithoutEvaluator` removes `evaluate`; `staleWithoutReconcile` separately removes `reconcile` |
| `holderEventuallyReleased` | `holderWithoutEvaluator` removes `evaluate` |
| `readyReachesQueue` | `readyWithoutMerger` removes all four per-request entry actions |
| `topReachesQueue` | `topWithoutMerger` removes all four per-request entry actions |

`holderEventuallyReleased` is stated for held request 4 and holder 2. It requires a later posted verdict not naming 2 after 2 stops being ready; merges and closes stop readiness. `readyReachesQueue` checks each of the four requests and observes actual queue membership, not a history flag saying it entered once before. `topReachesQueue` checks each of the four requests: one that is ready with no ready request ranked strictly above it reaches the queue, unless it stops being that first.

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

- `quint.main` is `merge_window_checks.qnt`, module `merge_window_checks`: TLC's five fixtures. The exhaustive stage runs every property there.
- The simulate stage overrides the module to `merge_window_full`: the full model with a transition counter. It samples every property that is not temporal.
- A fault counts as caught only when its run refutes the property it names. In a `--depth ci` run, the four safety faults are caught in the simulate stage, and `own-push-only` and `shared-head-per-member`, which name temporal properties, in the exhaustive stage. The build Job's `--stage exhaustive` runs all six in TLC, and each is caught on the fixtures (below).

The fixtures do not hold every action of R5, so for most of R5 the exhaustive stage does not check what the spec's check c-props asks of it. The full environment does not finish in TLC at the ci setting (below, "TLC, the full environment"); its actions are checked by the simulator only. This is open: the review's choice between a leaner model that finishes and the owner accepting the narrower evidence is not made in this change.

Outside the manifest, and recorded below: the full model's race and safety depth bounds in `race_bounds.qnt`, the measurements of the full environment, and the co-violation fixtures of `temporal_scenarios.qnt`.

## Commands and measured results

Two tools give the results below, and each table says which:

- The **simulator** (`quint run --backend=rust`) checks sampled finite traces of the full model, not all reachable states and not temporal properties. Its workload is seed 6540, 10,000 samples, at most 30 transitions, and one worker.
- **TLC** (`quint verify --backend=tlc`) checks every reachable state of a configuration, and the temporal properties under their fairness. Every TLC run below used the manifest's `ci` setting, 4 workers and a 4 GiB heap.

Measured on one development box (x86_64, 288 cores) on 2026-11-29, wall-clock seconds of the whole command. Up to 18 other TLC runs shared the box during the TLC measurements, so their times are upper bounds.

### The pipeline's command

In a private worktree of `legion/INFRA-6551` at `0c9f935f55d`, with this directory copied in and the entry below added to `tests/models/manifest.json`:

- `python3 tests/models/models.py validate` printed `manifest: valid (3 models)` and exited 0. As controls, the same entry with a fault naming the `violate` property `noRace`, or with a property that the main module does not declare, was refused.
- `python3 tests/models/models.py run merge-window --depth ci` exited 3 after 244 seconds: no check failed, and some did not run. Every property passed `typecheck` and `test`. All 13 non-temporal properties passed `simulate`: the six holds and `noRaceInOneTransition` held, `noRace` and `noRaceInTwoTransitions` were violated, and the four witnesses were observed. Each of the four safety faults was caught. The exhaustive stage printed `NOTRUN` for all 22 properties and for `own-push-only` and `shared-head-per-member`, because the command runs TLC only with `MODELS_JAVA=1`, in CI or a build Job.

The exhaustive results are from TLC run by hand with the pipeline's flags, below. Read by the pipeline's own `quint_verdict` (`models.py` at `0c9f935f55d`), each of the 22 runs gives `PASS`, and each of the six fault runs catches its fault.

### The simulator, full model

```sh
quint test merge_window_test.qnt --seed=6540
quint run merge_window_checks.qnt --main merge_window_full --backend=rust --n-threads=1 --seed=6540 \
  --max-samples=10000 --max-steps=30 --invariant=NAME     # a witness: --no-invariant --observation=NAME
```

Each definition control applies one patch to a private copy of `merge_window.qnt` and runs `quint test merge_window_test.qnt --seed=6540 --match=TEST`. Each made its test fail (exit 1, `Assertion failed` or `returned false`); the unchanged module passes all 23 tests.

| Check | Simulator result | Seconds |
| --- | --- | --- |
| All definition and queue tests | 23 passing | 7.312 |
| `quint typecheck` of `merge_window.qnt`, `merge_window_checks.qnt`, `merge_window_test.qnt`, `temporal_scenarios.qnt`, `race_bounds.qnt` | Each passes | 2.400, 3.016, 3.622, 2.658, 2.448 |
| Control: cross-project board ranks comparable (`rankTest`) | Test fails | 3.370 |
| Control: an approval at any head is ready (`readinessTest`) | Test fails | 3.447 |
| Control: a failed required check ignored (`readinessTest`) | Test fails | 3.470 |
| Control: queued readiness ignored (`readinessTest`) | Test fails | 3.866 |
| Control: unread checks count with no approval at the head (`unreadTest`, `readinessTest`) | Both tests fail | 3.806 |
| Control: a failure at an older checks head counts (`readinessTest`) | Test fails | 3.526 |
| Control: a lost event is recorded anyway (`lostEventNeedsReconcileTest`) | Test fails | 3.336 |
| Control: a failed conflict answer is never asked again (`failedConflictReadTest`) | Test fails | 3.293 |
| Control: `MERGE_LIMIT = 3` (`mergeLimitTest`) | Test fails | 3.424 |
| Control: the catalog lets a commit conflict with itself (`catalogHasNoSelfConflictTest`) | Test fails | 3.502 |
| Control: the shared-head rule before the decision (`sharedHeadTopEntersTest`, `sharedHeadTest`) | A test fails | 3.275 |
| Six safety properties together (`--invariants`) | No violation | 56.437 |
| `holdersHigher` alone, after its tie fix | No violation | 30.433 |
| `noRaceInOneTransition` | No violation | 22.682 |
| `noRaceInTwoTransitions` | Named violation | 3.375 |
| `noRace` | Named violation | 3.625 |
| `noRace`, at most 2 transitions (module `merge_window`, `--mbt`) | Named violation; the two-transition ITF in `traces/` | 2.839 |
| `someEntered` | Observed | 2.872 |
| `someHeld` | Observed | 3.824 |
| `someFreed` | Observed | 3.767 |
| `someLanded` | Observed | 3.613 |
| Deep bound: `holdersReady`, 50,000 samples, module `merge_window` (before the lean encoding) | No violation | 135.757 |

In the recorded race trace, request 1's approval event is lost, so the verdict posted for request 2 stays Free. Request 2 then enters on that post, while request 1 is ready and above it on GitHub. `raceEntry` becomes true while `badEntry` stays false: no current-post safety property was replaced to accommodate the race.

### TLC, the pipeline's fixtures

`merge_window_checks` keeps the full model's definitions, posted snapshots, system actions, queue limits, counters, loss and fairness, and starts each behavior in one of five fixed states:

| Fixture | Starting state | Environment action | Reaches |
| --- | --- | --- | --- |
| `close-holder` | Only 2 can enter; 2 holds 4 | Close 2 | `staleBecomesCurrent`, `holderEventuallyReleased`, the race, `own-push-only`, `window-dequeues` |
| `failed-holder` | The same | 2's required check fails, its approval staying | `approval-only` |
| `shared-head` | 2 is the top ready request; 3 shares 2's head and ranks below 1; 1 is ready between them; every pair of distinct heads conflicts; 4 closed | Close 1 | `topReachesQueue`, `shared-head-per-member` |
| `unread-issue` | 1 is ready above 2, which conflicts with it, and 1's issue link is unread | Close 1 | `unread-as-none` |
| `top-ready` | 1 is ready at P0, and 3 (a subject) does not conflict with it | Close 1 | `ignore-conflicts` |

**Its results do not establish the properties of the unrestricted model.**

```sh
quint verify merge_window_checks.qnt --main merge_window_checks --backend=tlc --tlc-config=CONFIG \
  --invariant=NAME          # or --temporal=NAME, or --no-invariant --observation=NAME
```

A negative result is accepted only as TLC's named counterexample (`Invariant ... is violated`, `Temporal property ... was violated`, or `Observed NAME`), never merely exit 1.

| Property | TLC result | Distinct states | Seconds |
| --- | --- | --- | --- |
| `entryRespectsCurrent`, `holdersReady`, `holdersConflict`, `highestNeverHeld`, `windowNeverDequeues` | Each holds | 298,050 each | 145.054, 135.376, 163.155, 133.870, 127.770 |
| `holdersHigher` (after its tie fix) | Holds | 298,050 | 106.944 |
| `noRaceInOneTransition` | Holds | 298,050 | 112.081 |
| `noRaceInTwoTransitions` | Violated: a race in two transitions | stopped at the counterexample | 15.981 |
| `noRace` | Violated | stopped at the counterexample | 15.111 |
| `someEntered`, `someHeld`, `someFreed`, `someLanded` | Each observed | stopped at the observation | 14.464, 14.177, 17.366, 16.803 |
| `staleBecomesCurrent` | Holds | 298,050 | 377.504 |
| `holderEventuallyReleased` | Holds | 298,050 | 284.249 |
| `readyReachesQueue` | Holds | 298,050 | 477.881 |
| `topReachesQueue` | Holds | 298,050 | 460.779 |
| `staleWithoutEvaluator` (control) | Violated: temporal counterexample | stopped at it (3,584) | 18.690 |
| `staleWithoutReconcile` (control) | Violated: temporal counterexample | stopped at it (3,653) | 19.097 |
| `holderWithoutEvaluator` (control) | Violated: temporal counterexample | stopped at it (6,804) | 17.763 |
| `readyWithoutMerger` (control) | Violated: temporal counterexample | stopped at it (2,333) | 18.626 |
| `topWithoutMerger` (control) | Violated: temporal counterexample | stopped at it (2,332) | 19.251 |

### TLC, the full environment

The review asked for an exhaustive module that holds every action of R5 and finishes at the ci setting. Each encoding below was bounded at 1,200 seconds; a run the bound stops has no result.

| Encoding | Slices that finished (distinct states, seconds) | Slices with no result at 1,200 s (distinct states, still queued) |
| --- | --- | --- |
| One family of R5 actions per behavior, chosen at init, on 3 requests (request 4 closed), with the leaner state | close-holder fixture (34,420; 31), shared-head (172,023; 65) | reviews (3,082,512 and 1,665,923 at 11 min, stopped by me), heads (3,399,867; 1,801,761), main (1,713,523; 349,533 at 11 min, stopped by me), dispatch (3,693,972; 2,917,694 at 11 min, stopped by me), lifecycle (2,102,835; 591,370 at 11 min, stopped by me) |
| The same families with the earlier state (copies of the facts in empty posts, a counter of passed groups) | — | dispatch (2,587,762 and 2,068,102 at 10 min, the last reading; no result) |
| One action of R5 per behavior, chosen at init, on 3 requests, with the leaner state | approve (1,803,709; 772), close-or-reopen (2,081,544; 882), person's removal (1,171,404; 567) | dismiss (2,887,370; 104,524), check result (2,887,572; 291,762), push (3,381,734; 1,792,827), main (2,522,090; 201,331), rank (4,080,818; 1,848,573), issue link (3,516,284; 1,011,402), failed read (3,470,774; 1,414,979) |

Most of the state comes from the queue with three requests that can enter, not from the environment: a single push to main and nothing else reaches over 2.5 million states. In the one family measured both ways (dispatch), the leaner state explored states about a quarter faster (1.41 million in 4 minutes against 1.39 million in 5), and neither run finished. A module holding every action, even one action per behavior, would have to explore the union of those slices, at least 28 million states, in each TLC run; the pipeline bounds each run at 1,800 seconds. No encoding of the full environment finishes, and this change does not narrow the manifest's exhaustive stage to pretend one does.

### TLC, other runs outside the manifest

| Check | TLC result | Seconds |
| --- | --- | --- |
| `noRace`, full model, depth at most 1 (`race_bounds.qnt`, `depthOne`) | No violation; 308 distinct states | 11.149 |
| `noRace`, full model, depth at most 2 (`depthTwo`) | Counterexample of two transitions | 12.090 |
| Six safety properties, full model, every behavior of at most 3 transitions (`depthThree`) | No violation; 2,605,896 distinct states | 378.397 |
| Six safety properties, full model with no depth bound (`init`, `step`), on the model before this round | **No result**. The 1,200-second limit stopped it at depth 7 with 31,775,500 distinct states found and 30,722,143 still on the queue | 1,200.046 |
| `failed-holder` fixture of `temporal_scenarios.qnt`, all three temporal properties | Hold; 1,281 distinct states | 21.636 |
| `queue-only` fixture of `temporal_scenarios.qnt`, all three temporal properties | Hold; 15,307 distinct states | 59.813 |

## Planted faults

Each patch in `faults/` is a repository-root `-p1` diff: run `git apply -p1 tests/models/merge-window/faults/NAME.patch` in a scratch copy of the repository. All six apply with zero fuzz and change only line 306 of `merge_window.qnt`, the `evaluate` call. Do not patch a property definition. The runs in the tables below used the same patches with an earlier hunk header; `patch` applied them at an offset, to the same call.

| Patch | Named property | Simulator, full model (seconds) | TLC, the pipeline's fixtures (seconds) |
| --- | --- | --- | --- |
| `own-push-only.patch` | `staleBecomesCurrent` | temporal: not sampled | Violated: temporal counterexample (18.747) |
| `approval-only.patch` | `holdersReady` | Named violation (4.072) | Violated (17.115) |
| `window-dequeues.patch` | `windowNeverDequeues` | Named violation (3.479) | Violated (16.760) |
| `unread-as-none.patch` | `entryRespectsCurrent` | Named violation (3.607) | Violated (16.136) |
| `ignore-conflicts.patch` | `holdersConflict` | Named violation (3.826) | Violated (18.192) |
| `shared-head-per-member.patch` | `topReachesQueue` | temporal: not sampled | Violated: temporal counterexample (17.265) |

The pipeline checks only the property a fault names. To know what else each fault breaks, every safety property and `noRaceInOneTransition` was sampled against each fault on the full model, and the temporal properties it does not name were checked in TLC. These co-violations follow from the same fault, and they are not the pipeline's checks:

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
      "exhaustive": {"workers": 8, "heap": "8G"}
    }
  },
  "inputs": []
}
```
