# Merge-window model

This Quint model separates the rule for a merge-window verdict from the evaluator that posts it. The evaluator computes from the facts Dispatch has recorded, and those facts can lack a lost GitHub event, so a posted verdict can be stale. Every safety property is checked against **every current posted verdict**, which is a post whose recorded facts equal the window's inputs as they are. The accepted race deliberately ignores that observation boundary.

The modeled production package is `packages/envoy/internal/dispatch/mergewindow`. The pure verdict is `Evaluate(Snapshot, Answers)` in `window.go`, and `mergewindowtest/harness.go` is the runtime harness. This is a design model, not a proof of the Go implementation. No Quint property has a binding Go test yet. The manifest entry names five Go replay tests as Go properties of their own ("Trace contract for the Go replays"). Four of them are in the window's package, in `model_replay_test.go` and `model_sequence_test.go`: `TestVerdictAgreesWithTheModel`, `TestWindowSequenceAgreesWithTheModel`, `TestCapturedTraceIsAcceptedByTheModel` and `TestConflictOnlySampleTakesEveryNonOrderEvent`. The fifth, `TestExplicitOrderAgreesWithTheModel`, is not, since the explicit-order evaluator is not on `main` at this revision, so the shared runner gives it no result.

The rule covers delivery rank, readiness, conflict answers, shared heads, native stacks (the window's spec, R7), explicit merge order (R16 to R18), and the queue rule R25: an entry already in the merge queue holds, at any rank and for its stay, a request whose head conflicts with it ("Entries already in the merge queue").

A model comment `plan-window:N` cites line N of the window plan at version 6, the plan whose rule the model follows. The window plan and the other records this document names (the window's spec, the model's spec and verification plan, the merge-order spec and plan, the decisions and the findings report) are design records kept outside this repository.

## Files

- `merge_window.qnt`: records, pure definitions, environment and system actions, properties and fairness controls, over two constants: the instance's requests `PRS` and heads `HEADS`. Its `init` and `step` are the full model. `step` is `stepWith(true)`. `stepWith(false)` is the same step without the four explicit merge order events (`environmentWith(false)`), the projection that a conflict-only replay samples. Every other module instantiates this one.
- `merge_window_checks.qnt`: two modules, on requests 1 to 4 and heads 1 to 8.
  - `merge_window_full` is the full model with a transition counter. The simulator samples it.
  - `merge_window_checks` is TLC's module at the `ci` depth: twelve fixed starting states chosen at init, each with one environment action. Each start exists for a property or a planted fault that the others cannot reach. Its `stackInit` starts from the four stack fixtures (`stack-run`, `stack-rank`, `stack-unready`, `shared-layer`) and its `orderInit` from the three explicit-order fixtures (`order-cycle`, `order-chain`, `order-queued`). Both are subsets of its `init`.
    It also declares the aliases that the manifest's `stackInit` and `orderInit` rows name ("Every original check and where it runs").
    Both modules declare `holdersReadyAtCi` and `windowNeverDequeuesAtCi`, the `ci`-only names that approval-only and window-dequeues violate ("Planted faults").
  - Each module names the properties of `merge_window.qnt`, so both tools check one text, and each adds the race's two length bounds.
- `merge_window_deep.qnt`, module `merge_window_deep`: the full environment on requests 1, 2 and 4 and heads 1 to 6, with GitHub's merge queue taken by its effects ("The deep module"). TLC checks it at the `deep` depth. It names every property and adds the race's length bounds. It also holds the bounded steps `stepWithin(K)`, the step's six parts, and the two inductive invariants with their Apalache starts.
  It also declares the aliases that the manifest's `ci` rows of this module name: the full environment, `stepWithin1` to `stepWithin4`, and the Apalache rows with their two start controls ("Every original check and where it runs").
- `merge_window_test.qnt`: 85 declared `quint test` cases. They cover rank, readiness, unread facts, shared heads (a member's own unread fact among them), native stacks, explicit merge order, entries already in the queue, and queue reads. A case count is not a result: each revision needs its own run.
- `race_bounds.qnt`: bounds **all** transitions of the full model, for the race's minimality and a bounded exhaustive check of the safety properties. Its terminal state stutters.
  The manifest checks it from `boundedInit` with `depthOne`, `depthTwo` and `depthThree`, through the aliases it declares ("Every original check and where it runs").
- `temporal_scenarios.qnt`: two four-request fixtures for the temporal co-violations of the approval-only and window-dequeues faults.
  The manifest checks the temporal properties on each fixture, from its own init and step, through the aliases it declares.
- `faults/`: sixteen patches of the model, which the manifest plants as 37 faults ("Planted faults"), and four `code-*.patch`, each a change of the window's production code that a Go replay must catch ("Trace contract for the Go replays").
- `controls/`: the eleven definition controls, each a patch of one definition of `merge_window.qnt` ("Definition controls").
- `traces/accepted-race.itf.json`: the canonical two-transition lost-enqueue trace in Informal Trace Format (ITF), with `merge_window_full::W::state` and `transitions`. `traces/accepted-race-original.itf.json` preserves the historical JSON values, source metadata, `enterAny` actions and choices as an archival control; only its whitespace follows the repository formatter. It is not a replay input of the current schema.

The tools are the shared runner's pins: Quint **0.35.0**, its Rust evaluator **0.8.0**, and for the exhaustive stage TLC from the pinned Apalache. The pins are in `.github/ci-tools.yaml`, and `go -C tools run ./models/cmd/models tools` installs them ([Tools](../README.md#tools)).

## Run the model

Run these from the repository root ([Commands](../README.md#commands)):

```sh
go -C tools run ./models/cmd/models validate
go -C tools run ./models/cmd/models list
go -C tools run ./models/cmd/models select --depth ci --model merge-window
go -C tools run ./models/cmd/models run merge-window --depth ci --jobs 4
go -C tools run ./models/cmd/models run merge-window --depth ci --stage test --jobs 1
go -C tools run ./models/cmd/models run merge-window --depth sim --seed 6540 --samples 2000 --steps 30 --jobs 2
go -C tools run ./models/cmd/models run merge-window --depth sim --seed 6540 --samples 2000 --steps 30 --property queuedConflictNeverFree --jobs 2
```

`run` defaults `--jobs` to the machine's CPU count, so name it on a shared machine. The exhaustive stage runs TLC only with `MODELS_JAVA=1` and the Java settings that `tools --java` prints. Without them, every TLC check reports `NOTRUN`, which is no result. Run it in CI or in a build Job (`job merge-window --depth deep --stage exhaustive`, [Build Jobs](../README.md#build-jobs)), not on a development machine. A run that its bound or the model's limit stops gives `NORESULT`, which is never a pass.

## State and definitions

`Facts.prs` has the instance's numbered pull requests: 1 to 4, or 1, 2 and 4 in the deep module. `DeliveryRank` keeps known/unread, issue presence, issue key, project, resolved priority and the issue's own board rank. `compareRank` orders by assigned priority first and uses board rank only within one project. It treats equal priority across projects as equal, and it puts an issue without priority above a request without an issue. The integer 5 represents an unassigned priority, not an additional assigned priority. The finite strings keep byte order, including `B` before `a`.

`readiness` returns plan-window's `Readiness`: ready or not, and the fact it could not read. It follows the rows of `TestReadyPullRequest` (plan-window:311-325) in this order:

1. A queued request is ready, whatever is unread.
2. `factsHead != head` gives Unread `state`.
3. An unread `reviews` entry gives Unread `reviews`.
4. With no approval at the head, and none carried to it through forward merges, the request is not ready and nothing is unread. Ready needs no checks fact for it, because the reconcile reads checks only for a request approved at its head or queued (plan-window:305).
5. No checks fact (`checksHead == 0`, the code's `ChecksHead == ""`) or an unread `checks` entry gives Unread `checks`.
6. Otherwise a required check that failed at the head makes it not ready. Checks read at an older head show no failure at this head, so the request is ready (plan-window:314).

A request approved only at an older head is still a subject of the window, but it is not ready as a holder. `admissible` is a separate abstraction of GitHub's admission: a subject with no failed required check and a passing posted head verdict can enter, also with an old approval. Other GitHub admission requirements are assumed satisfied at that entry.

The directional conflict relation is over `(change head, protected head)`, the conflict worker's answers at `Facts.base`. A push changes the answers that involve its new head and keeps the answers for unchanged inputs. Reusing a head already present reuses its answers. A merge to main changes the base and can change all answers. The answer catalog (`CATALOG`) is the initial edges, no edges, or every pair of **distinct** heads: a commit never conflicts with itself, since git's merge-tree of two identical commits finds no conflict.

`judge` follows plan-window's `Evaluate` steps 3 to 5 (plan-window:399-405) with every trunk `main`. A request Q counts against P when three things are true. Q is ready (a holder), or its readiness has an unread fact. Q is at another head. And one of Q's effective ranks is above every rank that P's change is compared at, a rank is unknown, or Q is an entry already in the merge queue (R25). A conflict answer names a holder, an unknown rank, or the state of an unread Q. A missing answer names the state of an unread Q, and the conflict for any other Q. `state.posted` is keyed by head and keeps both the verdict and the complete `Facts` used for it. All eight bounded heads are checked for current posted verdicts.

`evaluateHead` follows R6 as the window's spec version 15 states it. A head that several pull requests share is judged once, at the rank of the highest-ranked ready pull request at it (`topsAt`, by effective rank). It is held only by a pull request that holds that one, and every pull request at the head shows that verdict, while a queued one keeps Queued. A member whose own stack, delivery rank or readiness fact is unread (`subjectUnread`, R8) keeps its own verdict too, Not judged unless a holder names it, so the head fails ("A member's own unread fact at a shared head, found by the Go replay"). When none at the head is ready, each keeps its own verdict, and the head fails when one is Held or Not judged. Two top requests can tie (equal priority in different projects). The head is then judged at each and is held only when every top request is held, the reading that `topReachesQueue` requires. The rule before that decision stays as `evaluateHeadWith(..., perMember = true)`, the control that must deadlock. Under R7 (version 19) no subject's verdict, and so no head's, is held by a stack mate of another open pull request at its head ("Stacks").

### The window's inputs, Dispatch's records and a lost event

`state.facts` is the window's inputs as they are: GitHub's facts, Dispatch's own ranks, issue links, explicit orders and merge completions, and Dispatch's failed reads. `state.recorded` is what Dispatch holds and the evaluator reads. A GitHub event is delivered or lost:

- A delivered event writes its own fact into `recorded` and wakes the evaluator (plan-window:113, 282-287). A delivered queue move also includes a successful authoritative read of the whole queue. An entry, a landing, a group ejection and a person's removal each replace every recorded membership bit through `readQueueMembership`.
- A lost event writes nothing and wakes nothing, and a later unrelated event carries no lost fact. A successful queue read repairs lost membership only, never an unrelated approval, head, check, stack, rank, order or completion. The reconcile reads the other facts.

Rank and issue-link changes are Dispatch's own records (`api.EventsChannel`, plan-window:44), and a failed read is Dispatch's own write, so neither can be lost. `reconcile` stands for the window reconcile (`WindowReconcile.Pass`, `delivery/window_reconcile.go`) and the delivery reconcile's head pass (`reconcilePullRequestHeads`, `delivery/reconcile.go`). It records GitHub's facts, clears the unread entries its reads cover, and schedules an evaluation. It is enabled while Dispatch's records differ from the inputs or an unread entry stands.

The evaluator posts from `recorded`. A post made on records that lack a lost event is never current, so the properties do not read it, and `staleBecomesCurrent` requires the reconcile and a later evaluation to replace it.

A failed read marks a request's rank or issue link, its `reviews` or `checks`, or the conflict answer for the pair the evaluator asks about: the heads that Dispatch holds for request n and another request q. A pass asks every needed conflict question again (plan-window:409), so the pass after a failed answer reads it again, and that answer no longer fails. A pass that posts with a failed answer schedules the next pass.

A failed queue read is not represented separately from the queued Boolean. The model therefore does not check the code's unread queue place (`UnreadQueue`, `QueueStay`, and the `QueueHead` that the queue rule's change adds). A lost dequeue is an older recorded snapshot, not a failed read. The evaluator still reads only `recorded`; it does not look through a lost event into external reality. `queueReadClearsLostDepartureTest` covers how the next successful full queue read replaces that stale membership.

Computation and posting are one atomic model step. Overlapping passes, partial write failures and reordered responses inside a pass are not modeled.

### The queue

The external queue builds consecutive prefix groups in order, with independent group results and at most `BUILD_LIMIT = 3` groups. GitHub merges the front of a passed group, at most `MERGE_LIMIT = 2` requests: a passed group of three lands two and leaves the third queued, and the groups are built again. A failed or timed-out group ejects its final request. Queue changes invalidate built groups. A queue exit records both its members and its cause: landed, closed, group failed, group timed out, head pushed, or removed by a person. The no-removal observation compares the queue before and after the evaluator's step, and does not trust a persistent exit-cause label.

### Entries already in the merge queue

The window's spec, R25, says: "A pull request whose head conflicts with an entry already in the merge queue waits, whatever that entry's rank, until that entry leaves the queue. The window names that entry as the holder." The conflict is the one the worker answers for R3, asked about the entry's head.

- **The hold** (`queueHolds`, `judgeRun`). An entry holds when it is queued and lands on the default branch. `judgeRun` asks about it at any rank, and whether or not its trunk was read; it names it as the holder when the layer's change conflicts with its head and its trunk is known, and otherwise, on that conflict, reports the entry's unread state (R8), never a new success. A queued request is ready, so it also holds by rank where it ranks above.
- **The exceptions stay.** These hold nothing for each other, queued or not: a request at the same head or at the layer's head, the layers of one stack, and a stack mate of another open request at the subject's head (R7). A queued subject keeps Queued (R4), so one queued entry never holds another.
- **A shared head.** A shared head is judged at its top ready request (R6), so a top request whose head conflicts with a lower-ranked queued entry holds every unqueued member (`queuedEntryKeepsTheStackAndHeadExceptionsTest`). At a head where a request is itself queued, the one check stays successful for that stay (R4, R18). When the queued member is the head's top, an unqueued alias shows the queued top's diagnostic, free, and that gives no new success (`queuedAliasAtAConflictingHeadTest`).
- **The properties.**
  - `holdersHigher` accepts an entry already in the queue as a holder at any rank (`inQueue`).
  - `highestNeverHeld` lets a top request be held only by entries already in the queue.
  - `queuedConflictNeverFree` says that no current posted verdict frees a request whose head conflicts with an entry (queued, or one whose trunk read failed) while that entry stays queued. Its queued-stay exemption is per member, only where the member's judged top is itself queued, which `queuedWorkPreserved` checks; a member whose judged top is unqueued is still covered.
  - `holderEventuallyReleased` needs no change, since a queued holder is ready.
- **The fault.** `no-queue-hold` (`noQueueHold`) restores the rule before R25. It frees a ready request whose head conflicts with a queued entry of equal or lower rank, and it must violate `queuedConflictNeverFree`.

### Stacks

A stack is a run of layers that one merge lands (the window's spec, R7). Each pull request carries the code's fields. These are its head branch `headRef`, its base branch `baseRef`, the stack number `stack` (0 for no stack), and `stackKnown`, which says the stack was read at that head and base. The one repository's default branch, `main`, is every stack's trunk here.

- **Trunk** (`trunkOf`, `trunkKnown`; plan-window:399, `Evaluate` step 1). A stack read at the head and base gives its trunk. A read that found no stack gives the pull request's own base, so a pull request based on another branch with a known empty stack is no subject and holds nothing. A stack that was not read leaves the trunk unknown, unless the base is the default branch. A pull request whose trunk is unknown is still a subject, and its verdict is Not judged with the unread fact `stack`.
- **The landing run** (`chainOf`, `layerOn`; plan-window:400, step 2). The walk steps down by base branch to the trunk and answers the layers bottom first. It breaks in three places: where a step finds no open pull request (a closed lower layer, or a base branch no open pull request heads); where it finds two open pull requests on that head branch (an ambiguous branch, which the code steps onto neither); and where it returns to a layer it already walked. A broken chain is Not judged. The walk steps onto open rows only, as `ReadWindow` reads them (plan-window:138). PRS bounds the walk, so a chain of more layers than the instance has stands for the code's cap of 30.
- **One stack** (`sameStack`; Decision 16). Two pull requests are in one stack when they share a stack read at both their heads, or when one's chain reaches the other, so a lower layer needs no stack fact of its own. Neither counts against the other, whichever way they conflict.
- **Inheritance** (`lendersOf`, `effFrom`, `stackRunValid`; R7). A lower layer takes its own rank and each ready upper layer's effective rank while the validated run still needs it. Validation requires a whole chain, the upper layer's stack read at its head and base, no layer read in another stack, and readiness on the default trunk. A lower layer needs no stack read of its own. `maximalRanks` removes only known strictly dominated members: equal ranks, incomparable equal-priority project-board ranks and unread ranks stay. A change of readiness or stack recomputes the inheritance, and no board place is written.
- **The run's rank** (`runRanksIn`, `judgeIn`; R7). Each layer's change is compared at the maximal union of its ready layers' effective ranks. With no ready layer, each change uses its own layer's effective ranks. A lower layer requested alone inherits from ready upper layers too, so its own check cannot block the ready run above it. A conflict holder by rank must rank above every member, and no project board or member is selected by map order.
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

### Explicit merge order

An explicit merge order is Dispatch's own `merge_after` record between two issues (the merge-order spec, R1). It is not a native stack dependency: a stack is read from head and base branches, an order from the relation, and the rule reads the two apart. `Facts` carries:
- the relation `mergeAfter`, as pairs (dependent issue, predecessor issue);
- `ordersKnown`;
- the issues whose merge work has completed (`complete`);
- the issues whose completion could not be read (`completionUnread`).

A verdict keeps its conflict holders (`holders`, pull requests) apart from its order holders (`orderHolders`, each a predecessor's issue with the reason the check names). It lists in `unenforced` each predecessor whose order the check cannot enforce while a request at its head stays queued. The rule follows the evaluator's contract in the merge-order plan: "Snapshot input and transitive rank inheritance" (steps 1 to 7) and "Approved queued-work rule and its limit". The explicit-order evaluator is not on `main` at this revision.

- **The check unit** (`unitAt`, `unitOrders`; R18). One check authorizes every open pull request at its head and, for a stack member, the landing run its merge lands. Its orders are the orders of every request of that unit. So a stack run applies the orders of every layer it would land, and one unfinished predecessor holds the combined check even when another request at the head has none. A shorter run uses another head's check, so it does not take the longer run's orders.
- **The hold** (`orderPartWith`, `orderReason`; R16). Before entry, each predecessor of the check that has not completed its merge holds every request of the check that is not queued, ready or not. The verdict names it with its reason:
  - `unenforceable`: an open request of that predecessor is at the same head, so the two cannot enter separately.
  - `separate_entry`: the predecessor is a layer of a run the check would land, so a shorter run can enter first and the same entry cannot satisfy it.
  - `order_pending`: otherwise.
  An order holds even the top ready request or stack run.
- **Completion** (`complete`; contract, "Completion source"). Only a completed merge releases a hold. Closing the predecessor without a merge, losing its readiness, and landing one of its pull requests while its merge work continues release nothing. An issue can complete while a pull request of it is still open. The model takes completion as an environment event, since Dispatch's attribution decides it.
- **Inheritance** (`orderRound`, `orderRecv`, `effectiveRanksWith`; R17). Each waiting check unit lends its ready requests' effective ranks to each pending predecessor. Each issue passes received ranks through pending links of its own and of the checks its open requests use, including its own shorter stack run, never a longer run above it. Native and explicit-order inheritance compose. `ORDER_ROUNDS` bounds the fixpoint over four issue keys, and `orderFixpointTest` checks one more round on the chain fixture. Effective ranks keep only known undominated members, equal and incomparable ranks stay, and a request's own rank never falls.
- **Unread facts** (`orderBlind`, contract step 6). The model computes optimistic and pessimistic ranks, normalizes both, and adds unread `order` only where those effective sets differ. An extra strictly dominated lender cannot turn a known conflict into Not judged, but a higher or incomparable lender still can. Unread relations, or a waiting unit's unread order, blind the pass. An entirely unqueued head gets no success from that uncertainty, and the queued-stay exception keeps its diagnostics.
- **Work already queued** (R4, R18). A queued member keeps Queued and its one shared check stays successful, also when an unqueued alias stays Held for a known conflict or Not judged on an unread fact. Those member diagnostics stay visible. Known unfinished orders appear in the alias's `unenforced`, not in `orderHolders`, and unread orders stay unread diagnostics. When the queued member leaves, the current conflict and order holds become enforceable again. `queuedWorkPreserved` asserts the actual shared conclusion, and `queuedSharedConclusionPropertyControlTest` makes a false conclusion fail that property, even with a real conflict holder.
- **The waits of one snapshot** (`waitsOf`, `orderConflictAcyclic`; R13). Ready requests wait for conflict holders, an entry already in the queue among them. Subjects wait for the open requests of enforceable order holders. An `unenforceable` holder stays in the verdict and keeps an entirely unqueued head failed, but it is a diagnostic, not a graph edge. Enforceable waits beside it stay. The three-request ring with inheritance disabled stays as a failure control.

What the model leaves out here, each a named gap:
- The peer repositories of the contract (`Snapshot.Peers`). The model has one repository, so a dependent that lends rank from another repository is not exercised.
- The rules observation and its coverage (`RulesObservation`, `CoverageOf`), which decide whether an order may be written and enforced at all, and the `coverage_lost` notice with it.
- The issue tree's own waits (a parent's merge after its children, and the lifecycle cycles the storage refuses). The model keeps only the refusal of a self-order and of a cycle in `addOrder`.
- The sequence numbers of the relation and of a completion (`MergeOrder.Sequence`, `IssueMergeCompletion.Sequence`), since the model reads one snapshot.
- The reason strings and the summary text that a held line renders.
- A merge group's heads, which get success at once and which the model does not judge for order.

## Bounds and fairness

The unrestricted initial state has four open subjects, two of them initially ready, two projects, distinct heads and a directional conflict relation. This is one explicitly chosen finite initial configuration, not an enumeration of every possible initial configuration. The deep module starts from the same state without request 3.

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
| Push; approval; dismissal; check result; rank change; issue-link change; close; reopen; failed read; person's removal; external main advance; base or stack change | Each at most once per behavior, across all requests |
| Lost event | At most one per behavior, on any GitHub event: a review, a settlement, a push, a close, a reopen, a push to main, an entry, a landing, an ejection or a person's removal |
| Passed group results | Not counted. A built group passes at most once, and groups are built again only after a queue change (an entry, a landing, an ejection, a push, a close or a person's removal), of which a behavior has finitely many |
| Failed / timed-out group results | At most one of each per behavior |
| Base branches and stacks | `main` and the four head branches; stack 0 (none) or 1 |
| Explicit merge order | The four issue keys of the instance; at most one order recorded and at most one issue's merge completed per behavior; an order on the issue itself or one that closes a cycle is refused, as Dispatch's storage refuses it |
| All environment actions together | At most 17 per behavior, the sum of the per-kind bounds |

System actions do not spend the environment budget, except that a lost event on a queue move spends the one loss. Queue-result counters are separate from pushes and check results. A stutter is always available, including after all finite work is exhausted, so the end of the bounded environment is not reported as a deadlock.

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
| `orderHolderEventuallyReleased` | `orderHolderWithoutEvaluator` removes `evaluate` |

`holderEventuallyReleased` is stated for held request 4 and holder 2. If holder 2 stays unready, a later posted verdict must stop naming it, and a merge or close makes a request unready. If holder 2 becomes ready again before another verdict, the window judges the current facts instead of publishing a verdict for the lapse. A queued holder is ready, so the property asks nothing of an entry already in the queue until it leaves.
`readyReachesQueue` checks each request and observes actual queue membership, not a history flag saying it entered once before. `topReachesQueue` checks each request that is ready with no ready request ranked strictly above it, whose run GitHub would merge and whose explicit order is met: it reaches the queue, unless it stops being that first. An unfinished predecessor can hold even that request, and `orderHolderEventuallyReleased` checks that hold instead. An entry already in the queue can hold it too, until that entry lands or is ejected, which the queue's fairness gives. Once an issue's merge work has completed, no posted verdict names it as an order holder. Each temporal property's body (`staleSettles`, `readyEnters`, `holderReleased`, `topEnters`, `orderHolderReleased`) is written once in `merge_window.qnt`, and each module runs it under its own fairness.

### The deep module

`merge_window_deep` is the full environment for TLC: every environment action of R5 with its per-behavior bound and the one lost event, with the evaluator, the reconcile, every request's merger, the queue and the stutter. It instantiates `merge_window` and names its properties, so a planted fault patches the call it runs, and each property reads the same definitions as in the simulator's module. It reduces the state in three ways, and none of them loses a behavior that a property reads:

- **Three requests: 1, 2 and 4.** R3 allows 3 to 4. These three keep:
  - both assigned priorities (1 at P0; 2 and 4 at P1);
  - a ready holder above a held subject that conflicts with it (2 over 4, the pair that `holderEventuallyReleased` names);
  - the race: 1 enters and its `enqueued` event is lost, then 2 enters on its stale Free post;
  - the shared-head deadlock of the old rule: main moves so that every pair of distinct heads conflicts, 1 moves to P1 at board rank V between 2 and 4 and is approved, and 4 is pushed onto 2's head.
  Project B is reached by a change of issue link. Head 3 stays as a head with no request and its initial conflict answer (3, 2).
- **Heads 1 to 6.** Head 5 is the older head of the approvals of 1 and 4, so a push there brings an approval to the head. Heads 6, 7 and 8 carry no request, no approval and no initial conflict answer, and every catalog answer treats them alike (no edge, or an edge with every other head). A behavior pushes at most once, so it reaches at most one of them. A behavior that pushes to 7 or 8 is the behavior that pushes to 6 with the head renamed: every property reads a head only through the requests at it, and a post for a head with no subject is the same canonical post. No such symmetry holds among the requests: each starts with its own rank, approval and conflicts.
- **GitHub's merge queue by its effects.** In the full model a group is built, gets its result, and is merged or ejected, in separate steps. With three requests every prefix group fits under `BUILD_LIMIT = 3`, so the group steps can have exactly these effects on the queue: the first request lands; the first two land (`MERGE_LIMIT = 2` binds on a group of three); or the request at any place is ejected for a failed or a timed-out group, at most one of each per behavior. The deep module takes each effect as one step, `queueResult`, through the same `landing` and `ejection` as the full model, with the same loss and budgets. No property reads what the group steps add in between: the groups themselves, and the evaluator wake of each group result. Membership, which R25's hold reads, changes only at a landing or an ejection. A wake changes nothing when no pass is already pending, because Dispatch's records are then those of the last pass, which posted the verdicts a new pass would post. Only under the planted fault `window-dequeues` would that pass remove a queued request, and an entry's own pass reaches that anyway.

The deep module reaches stacks the same way the full model does, through the restack event: a pull request takes another's head branch as its base, and the two then land as one run. Its base branches are `main` and the four head branches of the unrestricted instance. So a base of `p3`, whose pull request the deep instance leaves out, is a base branch that no open pull request heads: a broken chain, which the code answers with the unread fact `the stack of #P`. Its typing lemma holds the stack fields, and both Apalache starts choose them.

A present post keeps its full copy of the facts. `current` compares them with the inputs, and a stale post's facts decide whether it becomes current again (a close and a reopen restore the facts), so a smaller record would change which posts the safety properties read.

## Properties and implementation boundary

Every Quint row below is **design-only**: no Quint property has a binding Go test at this revision. The Go rows are properties of their own, and the tests of four of them are in the window's package (`model_replay_test.go`, `model_sequence_test.go`).

| Property and kind | Modeled observation | Production function or boundary | Assumptions |
| --- | --- | --- | --- |
| `entryRespectsCurrent` — hold | Sticky entry-time observation: a current passing posted verdict agrees with `evaluateHead` on the window's inputs | `Evaluate`; the merger's reading of the head's check run | Recorded facts equal the inputs; GitHub admission assumptions above |
| `holdersReady` — hold | Every named holder in every current post satisfies `ready` | `Ready`, `Evaluate` | Same complete facts and required-check set |
| `holdersHigher` — hold | Every named holder is an entry already in the merge queue (R25), or has an effective rank (its own, or one a ready upper layer lends it) strictly above every rank of a set that the verdict was judged at. That set is the run ranks of one of the head's top ready requests; or, when none at the head is ready, those of the member's run; or, with no ready layer in that run, the effective ranks of one of its layers (`holderHigher`) | `CompareRank`, `Evaluate` | Resolved priority and own-project board order are the inputs |
| `holdersConflict` — hold | Every named holder receives the directional conflict edge from a layer that the merge of the pull request the verdict was judged for lands: its own head outside a stack | `Needed`, `Evaluate`, conflict-worker answer boundary | Worker answers are correct for the base and heads; an answer does not depend on the layer below |
| `highestNeverHeld` — hold | A pull request that holds others and that no such pull request ranks strictly above by effective rank (`topIn`) has no conflict holder other than an entry already in the merge queue (R25). An unfinished explicit predecessor can still hold it (R6, version 20), which `orderEntrySafe` and `orderHolderEventuallyReleased` check | `Ready`, `CompareRank`, `Evaluate` | Ties across projects are not strict precedence; a ready pull request on another trunk holds nobody |
| `queuedConflictNeverFree` — hold | No current posted verdict frees a request whose head conflicts with an entry already in the queue that lands on the default branch, or an entry whose trunk read failed (R8), while that entry stays queued. The stack and same-head exceptions apply, and the queued-stay exemption is per member, only where the member's judged top is itself queued (`queuedConflictIn`, `queuedConflictFreeIn`) | `Evaluate`, `Needed` (questions about each queue entry) | The conflict answer is the worker's at the base; the queue membership is GitHub's |
| `windowNeverDequeues` — hold | No evaluation step removes a queue member, whatever exit cause it records | Evaluator posting boundary; queue entry/exit handling | GitHub and a person's removals stay external actions |
| `stackNeverHoldsItself` — hold | Every holder is outside the stack of a pull request that the verdict was judged for (R7). It is also (R7 version 19) a stack mate, by facts read now, of no open pull request at the head (`holderOutsideStacks`) | `Evaluate` steps 2 to 4, R6's shared verdict | `oneStack` reads a stack fact at both heads or a chain's reach; `stackMates` reads only a stack read at both heads or a valid run (`stackRunValid`) |
| `orderEntrySafe` — hold | Sticky entry-time observation: no request entered at a head whose post was current, where no request was queued and a predecessor of that head's check had not completed its merge (`orderEntryUnsafe`, on the entry step) | The explicit-order evaluator (not on `main` at this revision); the merger's reading of the check run | Recorded facts equal the inputs; completion comes from Dispatch's attribution; the queued-work limit of R18 is the approved exception |
| `orderConflictAcyclic` — hold | On one current snapshot, the combined enforceable order waits and conflict waits (`waitsOf`) contain no cycle | The explicit-order evaluator's effective ranks; `Evaluate` | `unenforceable` stays a held diagnostic, not a wait; an unready subject has no conflict wait |
| `queuedWorkPreserved` — hold | Every current head with a queued member has a successful shared check; queued members keep Queued and no member carries an order holder | `Evaluate`'s shared conclusion; queue entry handling | Unqueued aliases keep their Held and Not judged diagnostics and known unenforced orders; a lost event can leave a non-current post |
| `staleBecomesCurrent` — hold, temporal | The inputs eventually have a matching posted snapshot | Event intake, the reconcile passes and the evaluator | Finite environment and stated fairness |
| `holderEventuallyReleased` — hold, temporal | A later verdict stops naming holder 2 if it stays unready | `Ready`, `Evaluate`, evaluator and reconcile passes | Finite environment and stated fairness, including queue results |
| `readyReachesQueue` — hold, temporal | A request that stays ready and admissible cannot stay outside the queue forever | Merger's entry boundary | Finite environment and stated fairness |
| `topReachesQueue` — hold, temporal | The top ready request by effective rank, whose run GitHub would merge apart from the window's own check and whose explicit order is met, reaches the queue (R6, spec version 15; R7) | `Evaluate` at a shared head and over a landing run; merger's entry boundary | Finite environment and stated fairness. Violated under the rules before the decisions: `no-inheritance` (finding 1) and `same-stack-alias-deadlock` (finding 2) |
| `orderHolderEventuallyReleased` — hold, temporal | Once a predecessor's merge work has completed, no posted verdict names it as an order holder | The explicit-order evaluator, the completion read, the evaluator and reconcile passes | Finite environment and stated fairness. A close without a merge and a lost readiness complete nothing |
| `staleWithoutEvaluator`, `staleWithoutReconcile`, `holderWithoutEvaluator`, `readyWithoutMerger`, `topWithoutMerger`, `orderHolderWithoutEvaluator` — violate, temporal | The temporal hold's body with the one fair action it depends on removed ("Bounds and fairness"): each must be violated | The same functions as the temporal hold it controls | Finite environment; the remaining fairness |
| `noRace` — violate | Entry is checked against the inputs regardless of the posted snapshot | Gap between evaluator posting and merger entry | The accepted stale-post race is permitted |
| `noRaceInOneTransition` — hold | No race within one transition: the race's minimality | Gap between evaluator posting and merger entry | A transition counter that saturates at 3 |
| `noRaceInTwoTransitions` — violate | A race within two transitions: the race's length is two | Gap between evaluator posting and merger entry | The same counter |
| `someEntered` — witness | An actual entry transition occurred | Merger's entry boundary | Same admission abstraction |
| `someHeld` — witness | An evaluator posted a held member | `Evaluate`, posting pass | Same rank, readiness and conflict definitions |
| `someFreed` — witness | An evaluator stopped naming holders for a previously held member | `Evaluate`, posting pass | Same definitions and scheduled evaluation |
| `someLanded` — witness | A queue transition marked a request landed | External GitHub merge queue | A group may pass and merge |
| `someStackLanded` — witness | One merge landed a run of layers | External GitHub merge queue | A merge group may hold a whole run |
| `someStackHeld` — witness | An evaluator posted a held member whose merge lands more than one layer | `Evaluate` over a landing run | Same rank, readiness and conflict definitions |
| `someOrderHeld` — witness | A current post holds a member for an unfinished explicit predecessor | The explicit-order rule | Same order and completion facts |
| `someOrderReleased` — witness | A current post frees a member of a check whose explicit predecessor has completed its merge | The explicit-order rule, the completion read | Same order and completion facts |
| `verdictAgreesWithTheModel` — hold, Go | `TestVerdictAgreesWithTheModel`: `Evaluate` gives the model's verdict at every state of the model's traces | `Evaluate`, `Ready`, `CompareRank` | In `model_replay_test.go`. Needs the pinned Quint; fails, never skips, without it. Conflict-only: a state with an explicit merge order fact fails |
| `windowSequenceAgreesWithTheModel` — hold, Go | `TestWindowSequenceAgreesWithTheModel`: the harness drives the evaluator, the reconcile and the queue handling through each trace's actions in order | `Evaluator.Pass`, `WindowReconcile.Pass`, the harness's queue and GitHub fakes | In `model_sequence_test.go`. Needs PostgreSQL and the pinned Quint; fails, never skips, without them |
| `capturedTraceIsAcceptedByTheModel` — hold, Go | `TestCapturedTraceIsAcceptedByTheModel`: a trace captured from the harness's integration test is one the model accepts | The harness's recorded events | In `model_sequence_test.go`, with its module `testdata/captured_trace.qnt`. Needs PostgreSQL and the pinned Quint; fails, never skips, without them |
| `conflictOnlySampleTakesEveryNonOrderEvent` — hold, Go | `TestConflictOnlySampleTakesEveryNonOrderEvent`: the conflict-only sample (`stepWith(false)`) reaches every environment event except the four order events | The replay's sampler | In `model_replay_test.go`, against the full model's sample of the same seed and bounds (`TestSampleTakesEveryEvent`). Needs the pinned Quint |
| `explicitOrderAgreesWithTheModel` — hold, Go | `TestExplicitOrderAgreesWithTheModel`: the explicit-order evaluator gives the model's order and conflict reasons, the queued alias's report among them | The explicit-order evaluator | Not on `main` at this revision |

### Record coverage and gaps

- `DeliveryRank`: all comparison inputs are present. `Priority *int` is represented by assigned values plus sentinel 5, and string board ranks are restricted to the finite ordered alphabet above. Parent inheritance and database resolution are outside the model, whose input is already resolved.
- `PullRequest`: number, head, facts and checks head, head and base refs, draft, queue membership, approval commits, carried approvals, failed checks, stack membership and knowledge, rank, and unread facts are present.
  - Reviewer identities and multiple equivalent approvals are projected to a set of approved commits.
  - Required-check names are projected to one representative failure bit. Pending and completed-success results are the same to `Ready`, and requirements other than the window's beyond the stack base's rules are assumed met at queue admission.
  - A stack is its number and whether it was read, with the default branch as every trunk, and a refused stack read is the unread fact `stack`. The code's `StackPlace` is a number and a trunk, so equal stack numbers here are equal places. The code keeps a failed stack read as `StackKnown` with the earlier stack and `stack` in `Unread`, and `stackReadNow` in `window.go` reads that row as not read now. A replay maps it to `stackKnown = false` here.
  - The unread queue place is a gap: `UnreadQueue`, `QueueStay`, and the `QueueHead` that the queue rule's change adds, with its question about an entry's last-read queue head.
- `Snapshot`: one repository and the default branch `main` are fixed. The base SHA is a symbolic version, pull requests are the map above, and merge groups are explicit external queue state. These are not modeled: the rule that makes the whole repository unread after failed reconciles (`Snapshot.Unread`, plan-window Decision 8), the actual required-check configuration, and repository discovery.
- `ConflictKey` / `Answers`: the base and directional head pairs are represented. `Below`, the head of the layer under the change, is not: the model's answer for a layer does not depend on what lies below it, and a stack's questions read the same relation. Answers come from a finite catalog: the initial directional edges, no edges, or every pair of distinct heads. A pushed new head changes only its incident edges. These are gaps, and the conflict worker's own tests must cover them: computing the answers with Git, squash construction, conflicts with main (`ConflictsWithBase`), worker method versions, caches and transport.
- `PullRequestVerdict` / `Holder`: kind, request number, holder numbers, unread reasons, order holders with their reason, and the predecessors a check cannot enforce are represented. The layer a holder conflicts with is in the rule (`judgeRun` asks per layer) but not in the verdict record. So a held line's named layer, its file list and its rendered text are not modeled, and neither are the titles and summaries that name a predecessor or say that a shared check cannot hold an alias while a member is queued.
- `MergeOrder` / `IssueMergeCompletion`: the relation between two issues, whether it was read, and whether an issue's merge work has completed or could not be read are represented. The gaps, named under "Explicit merge order", are the sequence numbers, the separate apply-order relation, the peer repositories' snapshots (`Snapshot.Peers`), and the rules observation that decides whether an order may be written and enforced (`RulesObservation`, `CoverageOf`, the `coverage_lost` notice).
- `HeadVerdict`: aggregation and the passing or failing conclusion are modeled. `ConflictsWithBase` and `MergeGroup` success verdicts, titles, summaries, truncation and GitHub check-run identifiers are gaps. A shared head keeps separate member numbers, and a shared head with no queued member can fail.
- `Needed`: relevant pairs are read from the abstract answer relation. Worker-query batching and evaluation order are not checked against the Go query planner.
- GitHub's group results are chosen freely, not proved from CI execution. These are gaps: batch timers, minimum group sizes, rebuilding optimizations, actual Git trees, GitHub's removal of a request that stops meeting another requirement, and the special merge-group check run. The no-dequeue property proves only that the window removes nothing directly, not that GitHub removes nothing.
- Every connection to production is a gap until its Go binding test exists. Passing model checks do not prove that the evaluator runs, that the reconcile timer fires, or that the GitHub adapter makes no dequeue call.

Events and the reconcile are coarser than the code in these ways. Each names the property it weakens:

- **Delivery delay.** A delivered event is recorded in the step that makes it, and its delay appears as the evaluator's lag. A reconcile read that began before a newer event's write is not modeled, so the code's guard against it (plan-window Decision 22, `updated_at`) is not checked. This weakens `staleBecomesCurrent`, which assumes a reconcile never undoes a newer event. No safety property reads a non-current post, so none is weakened.
- **One reconcile.** The window reconcile and the delivery head pass are one atomic action that reads every fact and clears every unread entry. In the code they run separately, and the CI record can lag by several CI-reconcile passes. GitHub's search index can trail an approval, and Dispatch's webhook redelivery sweep repairs some losses sooner. So only `readinessTest`, not an action, reaches the transient `factsHead != head` between the two passes. This weakens `staleBecomesCurrent` and `holderEventuallyReleased`, which assume the reconcile eventually reads every fact.
- **A merge's events.** One loss drops all of a merge's events together: each landed request's close, the push to main and the dequeues. A single lost close beside a delivered push to main is not reached. This weakens no property, since each is a lost event that the reconcile repairs.
- **Answers at an old base.** After a lost push to main, the worker answers at the base that Dispatch holds. For a head pushed meanwhile, the model keeps that old base's answers, where the code's worker computes them. Answers are chosen freely anyway (the conflict-computation gap above), so no property is weakened beyond that gap.
- **The evaluator's own 5-minute pass** (plan-window:381) is the evaluation that each reconcile schedules, not a separate action.

### Findings reported to the merge window's design, and their controls

The model found two behaviors of the rule before the window's spec version 19. Both were reported as findings with their traces (the findings report). The model added no rule to make a check pass (R9, and the model's spec, anti-goals). The window's native-stack inheritance decision answered both, R7 version 19 states it, and this model follows it ("Stacks"). Each finding stays as a control that restores the rule before the decision at the evaluator's call and must reproduce the saved failure.

1. **The lower layer's own rank.** A layer's own merge lands only itself and the layers below it. So the rule before the decision judged it at its own run's rank, while the layers above it were judged at the run's. Take the approved case of the run-rank decision: a ready top layer at P0, a ready lower layer at P1 board `U`, and a ready pull request at P1 board `B` that conflicts with the lower layer both ways. The top layer is Free, as the decision requires, the middle pull request is Held by the top layer, and **the lower layer is Held by the middle one**. GitHub merges a layer only when every layer below it passes its required checks. So the run cannot enter while the lower layer is held, and the middle pull request waits for a run that cannot merge, which violates `topReachesQueue`. **Decided:** the lower layer takes the upper layer's rank. **Control:** `no-inheritance` (`noInheritance`). `stackLowerLayerBlocksTheRunTest` pins its saved state with every fair action disabled, and its TLC run on the `stack-rank` fixture must violate `topReachesQueue` again. `nativeStackLowerAloneTakesTheUpperRankTest` and `nativeStackFullRunEntersTest` are the decided rule on the same state.
2. **A shared head that a layer joins.** A head that a stack layer shares with another pull request carries one check run, and R6 gives every pull request at it the top ready one's verdict. When that verdict names a holder in the layer's own stack, the layer's line says it waits for a pull request that its own merge lands. `judge` excludes a Q in the subject's stack, so the rule named such a holder only through another pull request at the head. `sharedHeadLayerTest` pins the case: 3 and 4 share a head, 4 is ready and held by 2, and 3 is the layer under 2, so 3's line names 2. GitHub then merges neither: 2's merge lands 3, whose head's check fails, and 4 waits for 2. **Decided:** a pull request at a layer's head imports no holder from that layer's stack, and `stackNeverHoldsItself` states it for every pull request at the head. **Controls:** `same-stack-alias` and `same-stack-alias-deadlock` (`sameStackAlias`). Under them `sharedHeadLayerTest` names 2 again, and `sharedHeadLayerOldRuleDeadlocksTest` pins the state with request 1 closed and every fair action disabled. On the `shared-layer` fixture they must violate `stackNeverHoldsItself` and `topReachesQueue`. `sharedHeadLayerNamesNoStackHolderTest` and `sharedHeadLayerStackEntersTest` are the decided rule on the same states.

Both had one root: a layer's verdict was read apart from the run that will land it, while GitHub reads every layer's check before it merges that run.

The shared-head deadlock used to violate the conflict-release and top-entry properties even when the evaluator ran. `sharedHeadTopEntersTest` replays the case under the current rule. `sharedHeadOldRuleDeadlocksTest` and the planted fault `shared-head-per-member` keep the old outcome visible.

A dismissed approval can be restored before the evaluator posts. If the holder then waits for an unfinished issue, it neither enters nor merges, so a new verdict that removes the hold need not come. `restoredApprovalBeforeEvaluationKeepsConflictHoldTest` observes the hold on current facts. `sustainedApprovalLossReleasesConflictHoldTest` observes the opposite case, where the approval does not return.

### A member's own unread fact at a shared head, found by the Go replay

`TestVerdictAgreesWithTheModel` ("Trace contract for the Go replays") found the model and the window's code apart at a shared head. Take the state of `sharedHeadMemberOwnUnreadChecksTest`: #3 is approved at head 2, which it shares with #2, and the read of its checks failed, so it is not ready and its readiness names `checks`; #2 is ready, is the head's top, and nothing holds it. The model showed #3 Free with no unread fact, and head 2 passing. The code shows #3 Not judged on `the checks of #3 at <head>`, and head 2 failing:

- `window.go`, `judge`: a subject whose own stack (lines 514-515), delivery rank (518-524) or readiness fact (525) is unread is marked `subjectUnread` (526). A repository unread as a whole marks every subject so too (511-512), a rule the model leaves out ("Record coverage and gaps").
- `window.go`, `judgeHead`: `// A shared passing check would let the unread member enter the queue, too.` and `case w.queued(i), own[k].subjectUnread:` (656-657) keep that member's own verdict, and a Not judged member fails the head (677-678).

The model's `evaluateHeadIn` kept the own verdict of a queued member alone and gave every other member the top's, so it dropped the member's own unread fact that `judgeRun` had just put in its verdict. A member whose own delivery rank is unread was shown the same way (`sharedHeadMemberOwnUnreadRankTest`: #4 at head 2, approved only at the older head 5, with the read of its issue link failed). No sampled trace reached either state; a probe of the first state found it.

The rule is R8 (the window's spec, b-r-unknown): a failed read gives no new success. It settled the earlier case of a subject's own unread delivery rank (`subjectOwnUnreadRankNeverFreeTest`, the own unread facts `judgeRun` adds), and it settles this one the same way. **The fix:** `subjectUnread` is the code's condition, written once: the subject's trunk not read or its chain broken, or `ownUnread`, its own unread delivery rank and readiness fact, which `judgeRun` adds to its verdict. `evaluateHeadIn` keeps the own verdict of a nonqueued member for which it holds. No property and no planted-fault field changed.

**The tests.** `sharedHeadMemberOwnUnreadChecksTest` and `sharedHeadMemberOwnUnreadRankTest` in `merge_window_test.qnt` pin both states: the member Not judged on its own fact (`checks`, `issue`), the top Free and the head failing, with a control in which the fact is read and the head passes. Both failed on the model before the fix, at the member's verdict. The scripted runs `sharedHeadOwnUnreadChecks` and `sharedHeadOwnUnreadRank` of `packages/envoy/internal/dispatch/mergewindow/testdata/model_scenarios.qnt` start from the same states, and `TestVerdictAgreesWithTheModel` replays each and requires the state it exists for. Before the fix it failed on each at state 0, head 2: `#3: the model says free, held by [], unread []; the code says not-judged, held by [], unread [checks] (["the checks of #3 at model-c"])`, and the same for #4 with `["the Dispatch issue of #4"]`.

The fix changed one earlier case. `sharedHeadTest` moved 4 onto 2's head with its facts still read at its old head 4, so 4's own `state` was unread, which its R6 assertion (4 not ready shows 2's verdict) did not mean; under the fix 4 kept its own Not judged verdict and the assertion failed. The test now reads 4's facts at its new head for that assertion, and asserts the R8 verdict for the old state: 4 Not judged on `state`. That assertion fails on the model before the fix.

## Interface to a larger system model

Consumed observations are issue identity and resolved rank, pull-request identity and head, approval and check facts at heads, conflict answers at a base, and queue events. Several of them can be stale, absent or reordered. An approval can be at an older head, head-scoped facts can be unread, and a GitHub event can be delayed, or lost until the reconcile reads GitHub. Rank and issue links are Dispatch's own records. Environment actions may occur in any enabled order. Cached input snapshots and overlapping or reordered posting passes are outside this atomic evaluator boundary.

Emitted observations are one posted verdict per head, with each member's number, kind, conflict holders (entries already in the queue among them), order holders, unread reasons and unenforced orders. The merger can enter a request on a passing **posted** verdict before it is recomputed. The window emits no removal. GitHub emits group creation, group results, and queue exits with causes. Under weak fairness, lag is finite but unbounded in steps; without it, the model permits indefinite lag.

The concepts shared with a workflow model are the issue key, the pull-request number and the pull-request head. A system projection keeps `state.facts.prs[n].rank.issueKey`, `state.facts.prs[n].head`, queue membership, `state.recorded` and `state.posted[head]`, including its member-number map and observed facts. It must not replace the head-keyed map with one verdict per request, drop the difference between unread and absent, merge Dispatch's records into the inputs, or read a stale pass as a current judgment. `entered`, `wasHeld`, `freed`, `landed` and the sticky safety flags are test observations, not emitted production fields. The enclosing system model is not defined here.

## Trace contract for the Go replays

The Go replays use `modelreplay.Quint(t).Run(t, modelreplay.RunOptions{...})` and `modelreplay.Replay` from `packages/envoy/modelreplay`, as the [lock test](../../../packages/envoy/modelreplay/fixturelock/lock_test.go) does. They read the saved race with `modelreplay.ReadITF`. They must call the window's own code (`Evaluate`, `Needed`, the harness's `Pass`, `Reconcile` and queue calls) and never a copy of the rule.

- **Sources.** `RunOptions.Main` is `tests/models/merge-window/merge_window_checks.qnt`.
  - `Module: "merge_window_full"` samples the full model (init `init`, step `step`).
  - `Module: "merge_window_checks"` samples the twelve fixtures. Its traces reach holds by an entry already in the queue at equal rank (for example `close-holder`, 3 held by the queued 2) within twelve steps.
  - `RunOptions` names no init or step, so the directed race is the saved file `traces/accepted-race.itf.json`, not a run.
    The saved file was written from this directory by `quint run merge_window_checks.qnt --main=merge_window_full --step=lostEnqueueStep --backend=rust --n-threads=1 --seed=6540 --max-samples=1 --max-steps=2 --mbt --invariant=noRace --out-itf=traces/accepted-race.itf.json`.
    That call reports the `noRace` violation, with the states `init`, `lostEnqueueStep(n=1, delivered=false)` and `lostEnqueueStep(n=2, delivered=true)`, and a final state with `raceEntry=true`, `badEntry=false` and `badOrderEntry=false`.
    It writes a replay fixture and is no check.
- **Variables.** The ITF state variable is `merge_window_full::W::state` or `merge_window_checks::W::state`, with `transitions`, and `envSlice` for the fixtures. Its record fields are those of `State` in `merge_window.qnt`:
  - `facts` and `recorded`: `Facts`, with `prs` a map from number to `PullRequest`, plus `conflicts`, `unreadConflicts`, `base`, `mergeAfter`, `ordersKnown`, `complete` and `completionUnread`;
  - `posted`: a map from head to `Posted`, which is `present`, `head`, `facts`, and `verdict` (`members`, a map from number to `PullRequestVerdict` with `number`, `kind`, `holders`, `orderHolders`, `unread` and `unenforced`, and `passes`);
  - `queue`, `groups`, `pending`, `ownPush`, `counts`, `lastExit`, and the test flags `entered`, `wasHeld`, `freed`, `landed`, `stackLanded`, `badEntry`, `badOrderEntry`, `raceEntry` and `badWindowExit`.
  - Kinds are `free`, `held`, `not-judged` and `queued`.
- **Actions** (`mbt::actionTaken`), with their picks (`mbt::nondetPicks`):
  - environment actions, each with `delivered`: `approve`, `dismiss`, `checks` (`failed`), `push` (`forward`, `nextHead`, `edges`), `changeRank` (`priority`, `board`), `changeIssue` (`hasIssue`, `project`), `closePR`, `reopen`, `failedRead` (`kind`, `q`), `restack` (`base`, `stack`), `removeByPerson`, `mainMoves` (`edges`), `addOrder` (`d`, `x`), `completeIssue` (`k`), `failedOrdersRead` and `failedCompletionRead` (`k`). All but `mainMoves`, `addOrder`, `completeIssue`, `failedOrdersRead` and `failedCompletionRead` also pick `n`.
  - system actions: `evaluate`, `reconcile`, `enterAny` (`n`, `delivered`), `build`, `groupResult` (`index`), `mergeGroup` (`index`, `edges`, `delivered`), `ejectGroup` (`index`, `delivered`), `stutter`, and `init`.
  - `groupResult` picks no result. Its result (`passed`, `failed` or `timed-out`) is read from the next state's `groups`.
  - Every environment action picks `delivered`, also one that ignores it.
  - The saved race's two steps are `lostEnqueueStep` (`n`, `delivered`).
- **Production fault controls** that the replays must catch, each as a planted change in the Go code that makes its test fail:
  - `TestVerdictAgreesWithTheModel`: a rank that compares board rank across projects, and readiness from an approval alone.
  - `TestWindowSequenceAgreesWithTheModel`: a reconcile pass whose body returns before it reads, and a window step that dequeues.
  - `TestExplicitOrderAgreesWithTheModel`: the order hold dropped, the order inheritance dropped, an order applied to work that already entered, and a completed predecessor's release withheld, each disagreeing on its intended record.
  - The queue rule's cases are compared through `Evaluate` on the traces above. This model defines no Go-side fault for the queue rule.

## How the shared runner runs this model

The manifest entry `merge-window` in [`../manifest.json`](../manifest.json) has these parts:

- **Properties.** 162 Quint properties and 5 Go properties.
  - The 33 original Quint properties: 12 holds, 5 temporal holds, 6 temporal violate controls, 2 violates and 8 witnesses.
    They set no stage and no selector, so each depth checks them on its own entry, except the two temporal holds that only `ci` checks (below).
  - Two `ci`-only aliases of original properties, `holdersReadyAtCi` and `windowNeverDequeuesAtCi`, with no stage and no selector (below).
  - 127 properties that run the original check rows at `ci` with their own selectors ("Every original check and where it runs"): 43 TLC holds, 35 temporal holds, 6 temporal violate controls, 3 TLC violates, 6 witnesses, 32 Apalache holds and 2 Apalache violates.
- **Faults.** 37 planted faults: the 17 original faults, and 20 that plant the same patches on the selector properties ("Planted faults").
  Ten of the original faults carry their `checks` matrix ("Fault co-violations: the complete historical observation matrix").
- **`ci`-only properties.** Every check before the merge runs at `ci`, so four original faults run there alone, each with a full-environment counterpart at `ci`:
  - `staleBecomesCurrent` and `orderHolderEventuallyReleased` name `depths: ["ci"]`, so their faults own-push-only and no-order-release run at `ci` alone.
    At `deep`, those faults' exhaustive observations, each at the `deep` fault bound and in a patched tree of its own, took the depth's TLC bounds to 22,080 s, above the 21,000 s that `validate` allows.
  - approval-only and window-dequeues violate `holdersReady` and `windowNeverDequeues` through the `ci`-only aliases `holdersReadyAtCi` and `windowNeverDequeuesAtCi`.
    Their exhaustive observations name the `ci`-only scenario aliases, which `deep` does not check, so at `deep` the runner could give those observations no result.
    `holdersReady` and `windowNeverDequeues` themselves stay at both depths, because unread-as-none, ignore-conflicts, shared-head-per-member and no-queue-hold, which `deep` runs, observe them.
  - The counterparts on the full environment, at `ci`: own-push-only-deep on `staleBecomesCurrentDeep`, no-order-release-deep on `orderHolderEventuallyReleasedDeep`, approval-only-deep on `holdersReadyDeep` and window-dequeues-deep on `windowNeverDequeuesDeep`.
- **Code.** `code` is `packages/envoy/internal/dispatch/mergewindow`.
- **`ci` depth.**
  - `simulate` samples `merge_window_full`: seed 6540, 10,000 samples, 30 steps.
  - `exhaustive` runs TLC, and Apalache for the Apalache rows, with 4 workers and an 8 GiB heap.
    The original properties run on `merge_window_checks`, the twelve fixtures.
    The selector properties run on their own entries: `merge_window_checks` from `stackInit` and from `orderInit`; `merge_window_deep` with its `step` and with `stepWithin1` to `stepWithin4`; `race_bounds`; `temporal_scenarios`; and Apalache on `merge_window_deep` from `init`, `inductiveInit` and `holdersInit`.
    Each hold group has a 17,200-second bound and each original temporal run 12,900 seconds.
    These are twice the two longest single-fixture TLC runs measured before this revision: 8,600 seconds for the queued-order fixture's safety and 6,449 seconds for the chain fixture's liveness.
    The selector properties and faults carry the bounds of "Per-row bounds", and every other run has the default 1,800 seconds.
  - The `test` stage runs `merge_window_test.qnt`.
  - The limit is 5 minutes.
- **`deep` depth.**
  - `simulate` samples `merge_window_full` with 50,000 samples of 30 steps and a new seed for each run.
  - `exhaustive` runs TLC on `merge_window_deep`, the full environment, with 8 workers and a 16 GiB heap.
  - The bounds are 3,540 seconds for the combined hold run, 600 for each temporal run, 60 for each other violate, 240 for each witness, 300 for each fault and 200 for each transpile. With the faults' exhaustive observations counted, `validate` counts 17,680 of the 21,000 seconds that it allows a model's `deep` TLC runs.

Both depths are required before the model merges: the `ci` checks, which include every original check row, and the `deep` full-environment proof alike.
Neither can complete within the runner's limits now:

- The `ci` exhaustive stage takes far longer than its 5-minute limit. Its runs before this revision took over two hours on single fixtures, and its selector rows carry bounds of up to 81,000 seconds each ("Bounds below the archived need, for the runner coordination").
- The full-environment hold run found 189 million distinct states in 30 minutes and was still at depth 9 when it was stopped ("Measurements of earlier revisions").
- Each `deep` bound above is the share that the 21,000-second allowance leaves, not a measured need. A run that reaches its bound gives `NORESULT`, which is no result.

## Every original check and where it runs

The recovered model ran 72 check rows through private shell runners, 19 of them with a planted fault (`runs/checks/*.txt` at source commit `4ed2b8c74e5`, which this directory no longer carries).
The manifest entry registers every row at the `ci` depth, the depth that every check before the merge runs (`go -C tools run ./models/cmd/models run merge-window --depth ci`).
A property's `quint` object names the main file, module, init, step, backend and Apalache step bound of its original row ([the manifest's fields](../README.md#manifest)), and its `stage` is `exhaustive`, the one stage that takes these selectors.
Each selector property names `depths: ["ci"]`, since the `deep` depth already checks the original properties on `merge_window_deep`.
Property names are unique across the model, so a predicate that runs again under another selector runs as a model-local alias: a definition equal to the one it names, declared in the module its row runs in.
No alias changes a predicate.
A fault row with a selector is a fault on the alias that carries that selector, and that alias, unpatched, is the fault's baseline.

| Entry | Main file and module | Original check files |
| --- | --- | --- |
| checks | `merge_window_checks.qnt`, `merge_window_checks` | `ci-states.txt`; `stack-native.txt` from `stackInit`; `order.txt` from `orderInit` |
| deep | `merge_window_deep.qnt`, `merge_window_deep` | `faults.txt`, the six `h-*.txt`, `holds.txt`, the seven `ind-*.txt`, `k1.txt`, `k2.txt`, `rest.txt`, `shared-k3.txt`, `shared-k4.txt`, and the four single-property files |
| race | `race_bounds.qnt`, `race_bounds` | `race.txt` |
| scenarios | `temporal_scenarios.qnt`, `temporal_scenarios` | `scenarios.txt` |

In the table below, S6 is `entryRespectsCurrent holdersReady holdersHigher holdersConflict highestNeverHeld windowNeverDequeues`.
N5 is `stackNeverHoldsItself queuedConflictNeverFree orderEntrySafe orderConflictAcyclic queuedWorkPreserved`, the five safety properties added since the rows were written.
T4 is `staleBecomesCurrent,holderEventuallyReleased,readyReachesQueue,topReachesQueue`, and T3 is T4 without `topReachesQueue`.
`<p>Deep` names, for each property p of the row's list, the alias of p with that suffix.
A selector is the entry, the init, the step and the backend, with the step bound of an Apalache row; `init` and `step` are each module's own.
"Hold group" is the `ci` depth's `hold` bound, 17,200 seconds, which the holds of one entry, init, step and backend share; every other bound is the row's own ("Per-row bounds").

| Original row | Label | Fault | Flags | Registered | Selector | Bound |
| --- | --- | --- | --- | --- | --- | --- |
| `ci-states.txt:1` | `ci-holds` | | `--invariants` S6 `noRaceInOneTransition` | S6 and `noRaceInOneTransition`, the original properties | checks, `init`, `step`, TLC | hold group |
| `ci-states.txt:2` | `ci-staleBecomesCurrent` | | `--temporal=staleBecomesCurrent` | `staleBecomesCurrent` | checks, `init`, `step`, TLC | 12,900 s (temporal kind) |
| `ci-states.txt:3` | `ci-holderEventuallyReleased` | | `--temporal=holderEventuallyReleased` | `holderEventuallyReleased` | checks, `init`, `step`, TLC | 12,900 s (temporal kind) |
| `ci-states.txt:4` | `ci-readyReachesQueue` | | `--temporal=readyReachesQueue` | `readyReachesQueue` | checks, `init`, `step`, TLC | 12,900 s (temporal kind) |
| `ci-states.txt:5` | `ci-topReachesQueue` | | `--temporal=topReachesQueue` | `topReachesQueue` | checks, `init`, `step`, TLC | 12,900 s (temporal kind) |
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
| `holds.txt:1` | `holds` | | `--invariants` S6 `noRaceInOneTransition` | `<p>Deep` for S6, `noRaceInOneTransition` and N5 | deep, `init`, `step`, TLC | hold group |
| `ind-ac.txt:1` | `ind-init` | | `--init=init --max-steps=0 --invariant=inductiveInvariant` | `inductiveInvariantAtInit` | deep, `init`, Apalache, 0 steps | 410 s |
| `ind-ac.txt:2` | `ind-implies` | | `--init=inductiveInit --max-steps=0 --invariants` S6 | `<p>FromInductiveStart` for S6 and N5 | deep, `inductiveInit`, Apalache, 0 steps | 2,200 s each |
| `ind-b-control.txt:1` | `ind-step-approval-only` | `approval-only` | `--init=inductiveInit --step=step --max-steps=1 --invariant=inductiveInvariant` | fault `approval-only-inductive-step` on `inductiveInvariantStep` | deep, `inductiveInit`, `step`, Apalache, 1 step | 18,720 s |
| `ind-b.txt:1` | `ind-step` | | `--init=inductiveInit --step=step --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStep` | deep, `inductiveInit`, `step`, Apalache, 1 step | 28,800 s |
| `ind-enter.txt:1` | `ind-step-enter` | | `--init=inductiveInit --step=stepEnter --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepEnter` | deep, `inductiveInit`, `stepEnter`, Apalache, 1 step | 16,200 s |
| `ind-environment.txt:1` | `ind-step-environment` | | `--init=inductiveInit --step=stepEnvironment --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepEnvironment` | deep, `inductiveInit`, `stepEnvironment`, Apalache, 1 step | 16,200 s |
| `ind-evaluate.txt:1` | `ind-step-evaluate` | | `--init=inductiveInit --step=stepEvaluate --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepEvaluate` | deep, `inductiveInit`, `stepEvaluate`, Apalache, 1 step | 16,200 s |
| `ind-queue.txt:1` | `ind-step-queue` | | `--init=inductiveInit --step=stepQueue --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepQueue` | deep, `inductiveInit`, `stepQueue`, Apalache, 1 step | 16,200 s |
| `ind-reconcile.txt:1` | `ind-step-reconcile` | | `--init=inductiveInit --step=stepReconcile --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepReconcile` | deep, `inductiveInit`, `stepReconcile`, Apalache, 1 step | 16,200 s |
| `ind-stutter.txt:1` | `ind-step-stutter` | | `--init=inductiveInit --step=stepStutter --max-steps=1 --invariant=inductiveInvariant` | `inductiveInvariantStepStutter` | deep, `inductiveInit`, `stepStutter`, Apalache, 1 step | 16,200 s |
| `k1.txt:1` | `temporal-k1` | | `--step=stepWithin1 --temporal=`T4 | `<p>WithinOne` for T4 and the added `orderHolderEventuallyReleased` | deep, `init`, `stepWithin1`, TLC | 18,690 s each |
| `k2.txt:1` | `temporal-k2` | | `--step=stepWithin2 --temporal=`T4 | `<p>WithinTwo` for T4 and the added `orderHolderEventuallyReleased` | deep, `init`, `stepWithin2`, TLC | 23,400 s each |
| `order.txt:1` | `order-holds` | | `--init=orderInit --invariants` S6 `stackNeverHoldsItself orderEntrySafe orderConflictAcyclic queuedWorkPreserved noRaceInOneTransition` | `<p>OnOrders` for those eleven | checks, `orderInit`, `step`, TLC | hold group |
| `order.txt:2` | `order-temporal` | | `--init=orderInit --temporal=orderHolderEventuallyReleased,topReachesQueue,readyReachesQueue,staleBecomesCurrent` | `<p>OnOrders` for those four | checks, `orderInit`, `step`, TLC | 12,900 s each |
| `order.txt:3` | `order-control-without-evaluator` | | `--init=orderInit --temporal=orderHolderWithoutEvaluator` | `orderHolderWithoutEvaluatorOnOrders`, a temporal violate | checks, `orderInit`, `step`, TLC | 12,900 s (temporal kind) |
| `order.txt:4` | `order-witness-held` | | `--init=orderInit --invariant=someOrderHeld` | `someOrderHeldOnOrders`, a witness | checks, `orderInit`, `step`, TLC | 1,800 s (witness kind) |
| `order.txt:5` | `order-witness-released` | | `--init=orderInit --invariant=someOrderReleased` | `someOrderReleasedOnOrders`, a witness | checks, `orderInit`, `step`, TLC | 1,800 s (witness kind) |
| `order.txt:6` | `order-fault-no-order-hold` | `no-order-hold` | `--init=orderInit --invariant=orderEntrySafe` | fault `no-order-hold-on-orders` on `orderEntrySafeOnOrders` | checks, `orderInit`, `step`, TLC | 1,800 s (fault kind) |
| `order.txt:7` | `order-fault-no-order-inheritance` | `no-order-inheritance` | `--init=orderInit --invariant=orderConflictAcyclic` | fault `no-order-inheritance-on-orders` on `orderConflictAcyclicOnOrders` | checks, `orderInit`, `step`, TLC | 1,800 s (fault kind) |
| `order.txt:8` | `order-fault-order-after-entry` | `order-after-entry` | `--init=orderInit --invariant=queuedWorkPreserved` | fault `order-after-entry-on-orders` on `queuedWorkPreservedOnOrders` | checks, `orderInit`, `step`, TLC | 1,800 s (fault kind) |
| `order.txt:9` | `order-fault-no-order-release` | `no-order-release` | `--init=orderInit --temporal=orderHolderEventuallyReleased` | fault `no-order-release-on-orders` on `orderHolderEventuallyReleasedOnOrders` | checks, `orderInit`, `step`, TLC | 12,900 s |
| `race.txt:1` | `race-depth-one` | | `--init=boundedInit --step=depthOne --invariant=noRace` | `noRaceInDepthOne`, a hold | race, `boundedInit`, `depthOne`, TLC | hold group |
| `race.txt:2` | `race-depth-two` | | `--init=boundedInit --step=depthTwo --invariant=noRace` | `noRaceInDepthTwo`, a violate | race, `boundedInit`, `depthTwo`, TLC | 60 s |
| `race.txt:3` | `safety-depth-three` | | `--init=boundedInit --step=depthThree --invariants` S6 | `<p>InDepthThree` for S6 and N5 | race, `boundedInit`, `depthThree`, TLC | hold group |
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
| `scenarios.txt:1` | `scenario-failed-holder` | | `--init=scenarioInit --step=failedHolderStep --temporal=`T3 | `<p>OnFailedHolder` for T3 and the added `topReachesQueue` and `orderHolderEventuallyReleased` | scenarios, `scenarioInit`, `failedHolderStep`, TLC | 60 s each |
| `scenarios.txt:2` | `scenario-queue-only` | | `--init=queueOnlyInit --step=queueOnlyStep --temporal=`T3 | `<p>OnQueueOnly` for T3 and the added `topReachesQueue` and `orderHolderEventuallyReleased` | scenarios, `queueOnlyInit`, `queueOnlyStep`, TLC | 70 s each |
| `shared-k3.txt:1` | `fault-shared-head-per-member-k3` | `shared-head-per-member` | `--step=stepWithin3 --temporal=topReachesQueue` | fault `shared-head-per-member-within-three` on `topReachesQueueWithinThree`, also registered as the row's unfaulted baseline | deep, `init`, `stepWithin3`, TLC | fault 26,040 s; baseline 23,400 s |
| `shared-k4.txt:1` | `fault-shared-head-per-member-k4` | `shared-head-per-member` | `--step=stepWithin4 --temporal=topReachesQueue` | fault `shared-head-per-member-within-four` on `topReachesQueueWithinFour`, also registered as the row's unfaulted baseline | deep, `init`, `stepWithin4`, TLC | fault 46,800 s; baseline 23,400 s |
| `stack-native.txt:1` | `stack-holds` | | `--init=stackInit --invariants` S6 `stackNeverHoldsItself noRaceInOneTransition` | `<p>OnStacks` for those eight | checks, `stackInit`, `step`, TLC | hold group |
| `stack-native.txt:2` | `stack-topReachesQueue` | | `--init=stackInit --temporal=topReachesQueue` | `topReachesQueueOnStacks` | checks, `stackInit`, `step`, TLC | 12,900 s (temporal kind) |
| `stack-native.txt:3` | `stack-fault-no-inheritance` | `no-inheritance` | `--init=stackInit --temporal=topReachesQueue` | fault `no-inheritance-on-stacks` on `topReachesQueueOnStacks` | checks, `stackInit`, `step`, TLC | 130 s |
| `stack-native.txt:4` | `stack-fault-same-stack-alias` | `same-stack-alias` | `--init=stackInit --invariant=stackNeverHoldsItself` | fault `same-stack-alias-on-stacks` on `stackNeverHoldsItselfOnStacks` | checks, `stackInit`, `step`, TLC | 1,800 s (fault kind) |
| `stack-native.txt:5` | `stack-fault-same-stack-alias-top` | `same-stack-alias` | `--init=stackInit --temporal=topReachesQueue` | fault `same-stack-alias-deadlock-on-stacks` on `topReachesQueueOnStacks` | checks, `stackInit`, `step`, TLC | 12,900 s |
| `stack-native.txt:6` | `stack-fault-per-layer-rank` | `per-layer-rank` | `--init=stackInit --invariant=holdersHigher` | fault `per-layer-rank-on-stacks` on `holdersHigherOnStacks` | checks, `stackInit`, `step`, TLC | 1,800 s (fault kind) |
| `stack-native.txt:7` | `stack-fault-no-stacks` | `no-stacks` | `--init=stackInit --invariant=stackNeverHoldsItself` | fault `no-stacks-on-stacks` on `stackNeverHoldsItselfOnStacks` | checks, `stackInit`, `step`, TLC | 1,800 s (fault kind) |
| `stack-native.txt:8` | `stack-fault-top-layer-only` | `top-layer-only` | `--init=stackInit --invariant=entryRespectsCurrent` | fault `top-layer-only-on-stacks` on `entryRespectsCurrentOnStacks` | checks, `stackInit`, `step`, TLC | 1,800 s (fault kind) |
| `stack-native.txt:9` | `stack-temporal` | | `--init=stackInit --temporal=`T4 | `<p>OnStacks` for T4; `topReachesQueueOnStacks` is shared with `stack-native.txt:2` | checks, `stackInit`, `step`, TLC | 12,900 s each (temporal kind) |
| `staleBecomesCurrent.txt:1` | `staleBecomesCurrent` | | `--temporal=staleBecomesCurrent` | `staleBecomesCurrentDeep` | deep, `init`, `step`, TLC | 81,000 s |
| `topReachesQueue.txt:1` | `topReachesQueue` | | `--temporal=topReachesQueue` | `topReachesQueueDeep` | deep, `init`, `step`, TLC | 81,000 s |

Two rows share one target: `stack-native.txt:2` and `stack-native.txt:9` both check `topReachesQueue` from `stackInit` with the same step and backend, so both map to `topReachesQueueOnStacks`.
No other two rows share a target.

The property lists of six rows also owe each property added since they were written, and the table registers each:

- `holds`, the full environment's combined hold row, owes N5: `<p>Deep`.

- `safety-depth-three` and `ind-implies` owe N5: `<p>InDepthThree` and `<p>FromInductiveStart`.

- `h-implies` owes `queuedConflictNeverFree`, which `holdersInvariant` now carries: `queuedConflictNeverFreeFromHoldersStart`.

- `temporal-k1` and `temporal-k2` owe `orderHolderEventuallyReleased`: both rows were written before the explicit-order step, and the deep step includes the order events through `W::environment`.

- The scenario rows owe `topReachesQueue` and `orderHolderEventuallyReleased`.

- The `deep` depth's own check of `orderHolderEventuallyReleased` and its run of `no-order-release`, which became `ci`-only ("How the shared runner runs this model"), stay on the full environment at `ci` as two rows that answer no original check row: `orderHolderEventuallyReleasedDeep` (deep, `init`, `step`, TLC, 81,000 s) and the fault `no-order-release-deep` on it (12,900 s).

The two start controls of the Apalache rows are registered too:

- **Induction start nonvacuity**: `noRaceFromInductiveStart`, a `violate` of `noRace` from `inductiveInit` (deep, Apalache, 0 steps, 150 s).
  It must find a counterexample, so `inductiveInit` admits a state and the kept result "`inductiveInvariant` implies the six safety properties" is not vacuous.
  Recorded result: violated as required, in 72 s with a 12 GiB heap (dispatch://INFRA-6540/artifact/induction-start-nonvacuity-md).

- **Holders start nonvacuity**: `holdersStartIsEmpty`, a `violate` from `holdersInit` (deep, Apalache, 0 steps, 13,680 s) of a predicate that every state violates.
  It finds a counterexample exactly when `holdersInit` admits a state, so an empty start fails it.
  No result is recorded yet.

Each stack and order fault must still reproduce its original failure on its fixture.
`no-inheritance` gives finding 1 (`topReachesQueue`) on `stack-rank`, and `same-stack-alias` gives finding 2 on `shared-layer` for both `stackNeverHoldsItself` and `topReachesQueue`.
`no-order-hold` violates `orderEntrySafe` on `order-cycle`, `no-order-inheritance` violates `orderConflictAcyclic` on `order-cycle`, `order-after-entry` violates `queuedWorkPreserved` on `order-queued`, and `no-order-release` violates `orderHolderEventuallyReleased` on `order-cycle` or `order-chain`.
The `stackInit` and `orderInit` rows narrow each fault to its file's fixtures, as the original rows did; the selector contract has no init of one fixture, so the counterexample's `envSlice` shows which fixture it came from.

Two original invocations were not check rows, and the manifest registers neither:

- The `noStuckTop` search with `shared-head-per-member`: a simulation of `merge_window_deep` with `stepWithin3`, 200,000 samples of at most 14 steps.
  A per-row init and step exist only in the exhaustive stage, so the shared runner cannot take this simulation's step.
  Its results are history ("With `stepWithin(K)`" under "Measurements of earlier revisions"), and the exhaustive rows `topReachesQueueWithinThree` and `shared-head-per-member-within-three` check the same fault on the same step.

- The call that wrote the saved race, a replay fixture and no check ("Trace contract for the Go replays").

### Per-row bounds

A non-temporal TLC hold names no bound of its own: the holds of one entry, init, step and backend share one run under the `ci` depth's `hold` bound ([TLC time bounds](../README.md#tlc-time-bounds)).
Every other selector row and selector fault names its bound from the archived run of the same check ("Measurements of earlier revisions"), by one rule.
The bound is twice the archived wall time, scaled by the archived run's parallelism over the `ci` depth's 4 workers where the run had more, rounded up to 10 seconds, and at least 60 seconds.
The parallelism is the run's TLC worker count, or 13 for the `stepWithin(K)` runs, whose record says TLC's liveness checks kept 7 to 13 cores busy; an Apalache run had one solver thread.
For a run that gave no result, the rule applies to the time it was stopped at, which is a lower bound of the need, not a measured need.
A row with no archived run of its own takes the bound named in the table below.
The margin is the factor of 2 over the archived time.
No bound was lowered to fit a budget, and no worker count, heap, sample count, step count or fairness changed.

| Rows | Bound | Archived run | Computation |
| --- | --- | --- | --- |
| `staleBecomesCurrentDeep`, `holderEventuallyReleasedDeep`, `readyReachesQueueDeep`, `topReachesQueueDeep`, `orderHolderEventuallyReleasedDeep` | 81,000 s | None of their own. The full environment's hold run, which explores the same states, gave no result at 1,800 s with 90 workers | 2 × 1,800 × 90/4, a lower bound |
| `staleWithoutEvaluatorDeep`, `staleWithoutReconcileDeep`, `holderWithoutEvaluatorDeep`, `readyWithoutMergerDeep`, `topWithoutMergerDeep` | 5,720; 2,970; 4,740; 1,140; 1,160 s | 381, 198, 316, 76 and 77 s with 30 workers | 2 × t × 30/4 |
| `noRaceDeep`, `noRaceInTwoTransitionsDeep` | 140; 120 s | 9 and 8 s with 30 workers | 2 × t × 30/4 |
| `someEnteredDeep`, `someHeldDeep`, `someFreedDeep`, `someLandedDeep` | 120; 140; 1,140; 170 s | 8, 9, 76 and 11 s with 30 workers | 2 × t × 30/4 |
| `own-push-only-deep`, `approval-only-deep`, `window-dequeues-deep`, `unread-as-none-deep`, `ignore-conflicts-deep` | 4,820; 140; 180; 440; 140 s | 321, 9, 12, 29 and 9 s with 30 workers | 2 × t × 30/4 |
| `shared-head-per-member-deep` | 54,000 s | No result at 3,600 s with 30 workers | 2 × 3,600 × 30/4, a lower bound |
| `<p>WithinOne` | 18,690 s each | The four temporal holds together held in 47.9 min (2,874 s); `orderHolderEventuallyReleasedWithinOne` has no run of its own | 2 × 2,874 × 13/4 |
| `<p>WithinTwo` | 23,400 s each | No result at 3,600 s | 2 × 3,600 × 13/4, a lower bound |
| `topReachesQueueWithinThree`, `topReachesQueueWithinFour` | 23,400 s each | No TLC run of the sound model; each state graph holds `stepWithin2`'s, which gave no result at 3,600 s | as `<p>WithinTwo`, a lower bound |
| `shared-head-per-member-within-three` | 26,040 s | Caught at 4,006 s with 90 workers | 2 × 4,006 × 13/4 [Inference: the record names 7 to 13 busy cores for K = 1 and 2 only] |
| `shared-head-per-member-within-four` | 46,800 s | No result at 7,200 s with 90 workers | 2 × 7,200 × 13/4, a lower bound |
| `inductiveInvariantAtInit` | 410 s | Held in 201 s | 2 × 201 |
| `<p>FromInductiveStart` | 2,200 s each | The six safety properties together held in 1,096 s; N5 have no run of their own | 2 × 1,096: each row checks one invariant after the same start |
| `noRaceFromInductiveStart` | 150 s | Violated in 72 s | 2 × 72 |
| `inductiveInvariantStep` | 28,800 s | No result at 4 h | 2 × 14,400, a lower bound |
| `inductiveInvariantStep<part>` | 16,200 s each | No result at 2 h 15 min | 2 × 8,100, a lower bound |
| `approval-only-inductive-step` | 18,720 s | No result at 2 h 36 min | 2 × 9,360, a lower bound |
| `holdersInvariantAtInit`, `holdersInvariantStep<part>` | 13,680 s each | No result at 1 h 54 min, and at 1 h 51 min to 1 h 54 min for the parts | 2 × 6,840, a lower bound |
| `<p>FromHoldersStart`, `holdersStartIsEmpty` | 13,680 s each | None of their own; the six step checks from `holdersInit` were still checking that start when they were stopped, at 1 h 51 min to 1 h 54 min | 2 × 6,840, a lower bound |
| `<p>OnOrders` temporal holds | 12,900 s each | The `order-chain` fixture's liveness, one of the three order fixtures, held in 6,449 s; its record names no worker count, so no scaling applies | 2 × 6,449 |
| `no-order-release-on-orders`, `no-order-release-deep`, `same-stack-alias-deadlock-on-stacks` | 12,900 s | None of their own | the `ci` temporal bound of the properties they patch |
| `no-inheritance-on-stacks` | 130 s | Finding 1: `topReachesQueue` under the rule before inheritance failed on `stack-rank` in 64 s over the twelve fixtures, 4 workers | 2 × 64 |
| `<p>OnStacks` temporal holds, `orderHolderWithoutEvaluatorOnOrders` | `ci` temporal bound, 12,900 s | None from `stackInit` or `orderInit` | no own timeout |
| `someOrderHeldOnOrders`, `someOrderReleasedOnOrders`, the five safety faults on stacks and orders | default, 1,800 s | None from `stackInit` or `orderInit` | no own timeout |
| `noRaceInDepthTwo` | 60 s | 8 s with 4 workers | 2 × 8, raised to the 60-second floor |
| `<p>OnFailedHolder` | 60 s each | The three temporal properties together held in 10 s with 4 workers; the two added have no run of their own | 2 × 10, raised to the 60-second floor |
| `<p>OnQueueOnly` | 70 s each | The three together held in 32 s with 4 workers; the two added have no run of their own | 2 × 32 |

## Planted faults

Each model patch in `faults/`, every one but the four `code-*.patch` of the Go replays, is a repository-root `-p1` diff that changes only the `evaluate` call of `merge_window.qnt`, which every module runs. Each sets one field of the `Faults` record that the sound call passes as `SOUND`. No patch changes a definition that a property reads. The runner applies each one in a scratch tree of its own.

| Fault (patch) | Field | Named property | What it restores or breaks |
| --- | --- | --- | --- |
| `own-push-only` | `ownPushOnly` | `staleBecomesCurrent`, which only `ci` checks | The evaluator posts only at a request's own push |
| `approval-only` | `approvalOnly` | `holdersReady`, through the `ci`-only alias `holdersReadyAtCi` | Readiness by approval alone |
| `window-dequeues` | `dequeue` | `windowNeverDequeues`, through the `ci`-only alias `windowNeverDequeuesAtCi` | A window step removes queued requests |
| `unread-as-none` | `unreadAsNone` | `entryRespectsCurrent` | An unread issue link is read as no issue |
| `ignore-conflicts` | `ignoreConflicts` | `holdersConflict` | A hold by any ready request of higher rank, conflict or not |
| `no-queue-hold` | `noQueueHold` | `queuedConflictNeverFree` | The rule before R25: a ready request whose head conflicts with a queued entry of equal or lower rank is freed |
| `shared-head-per-member` | `perMember` | `topReachesQueue` | The shared-head rule before R6's decision, the control that must deadlock |
| `top-layer-only` | `topLayerOnly` | `entryRespectsCurrent` | Judges only a stack's top layer (R8's mutant) |
| `no-stacks` | `noStacks` | `stackNeverHoldsItself` | Reads no stack at all, the control for the layers' noninteraction |
| `per-layer-rank` | `perLayerRank` | `holdersHigher` | The stack rule before the run-rank decision |
| `no-inheritance` | `noInheritance` | `topReachesQueue` | The rank rule before the native-stack inheritance decision: finding 1 |
| `same-stack-alias` | `sameStackAlias` | `stackNeverHoldsItself` | The shared-head rule before R7 version 19: finding 2's state |
| `same-stack-alias-deadlock` (`same-stack-alias.patch`) | `sameStackAlias` | `topReachesQueue` | The same rule: finding 2's deadlock |
| `no-order-hold` | `noOrderHold` | `orderEntrySafe` | Drops the order hold and keeps the inheritance |
| `no-order-inheritance` | `noOrderInheritance` | `orderConflictAcyclic` | Keeps the order hold and lends no rank: the three-request ring |
| `order-after-entry` | `orderAfterEntry` | `queuedWorkPreserved` | Applies an order to work that already entered |
| `no-order-release` | `noOrderRelease` | `orderHolderEventuallyReleased`, which only `ci` checks | Reads no predecessor's merge as completed |

These four faults run at `ci` alone, as "How the shared runner runs this model" says.
approval-only names `holdersReady` and window-dequeues names `windowNeverDequeues`, each through an alias that equals it and that only `ci` checks, in the same simulation and fixture scope as the property.
The alias keeps the fault from running at `deep`, where its exhaustive observations of the `ci`-only scenario aliases could have no result and would add to the `deep` cap, while `deep` still checks the property itself.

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
| `no-order-hold-on-orders` | `no-order-hold` | `orderEntrySafeOnOrders` | `order.txt:6` |
| `no-order-inheritance-on-orders` | `no-order-inheritance` | `orderConflictAcyclicOnOrders` | `order.txt:7` |
| `order-after-entry-on-orders` | `order-after-entry` | `queuedWorkPreservedOnOrders` | `order.txt:8` |
| `no-order-release-on-orders` | `no-order-release` | `orderHolderEventuallyReleasedOnOrders` | `order.txt:9` |
| `no-order-release-deep` | `no-order-release` | `orderHolderEventuallyReleasedDeep` | none: the `deep` depth's run of `no-order-release`, which became `ci`-only |

A fault may also violate a property that follows from the same fault.
Each of the ten original faults that the historical observation matrix names carries that matrix as its `checks`, the three explicit-order additions and `no-queue-hold` → `entryRespectsCurrent` with their causes among them ("Fault co-violations: the complete historical observation matrix").
A must-hold observation that the patched model violates fails the run, and a permitted co-violation that stays clean is reported as not observed.
The other 27 faults carry no `checks`, since no historical observation names them, so each checks only the property it names.

### Definition controls

Each control is a patch in `controls/` that changes one definition of `merge_window.qnt`, never the `evaluate` call that the planted faults change and never a test.
Each ran through the shared runner on a patched copy of the repository at this revision: `git -C <copy> apply -p1 tests/models/merge-window/controls/<control>.patch`, then `go -C tools run ./models/cmd/models run merge-window --depth ci --stage test --jobs 1` in that copy.
The named test must fail, and the unpatched repository's `test` stage passes ("Results at this revision").
The eleven controls were first measured at `bce832156ee`, when the module had 23 cases, through `quint test --match`.
The results below are this revision's, measured on 2026-12-05 over all 80 cases at 10,000 samples and seed 6540.

| Control (patch) | Definition it changes | Test that must fail | Result at this revision |
| --- | --- | --- | --- |
| Cross-project board ranks comparable (`cross-project-rank`) | `compareRank` | `rankTest` | `test` FAIL: `rankTest` fails, with 4 of 80 cases; 207.3 s |
| An approval at any head is ready (`approval-at-any-head`) | `readiness` | `readinessTest`, `verdictTest` | `test` FAIL: both fail, with 28 of 80 cases; 94.4 s |
| A failed required check ignored (`failed-check-ignored`) | `readiness` | `readinessTest` | `test` FAIL: `readinessTest` fails, with 2 of 80 cases; 171.8 s |
| Queued readiness ignored (`queued-readiness-ignored`) | `readiness` | `readinessTest` | `test` FAIL: `readinessTest` fails, with 9 of 80 cases; 158.1 s |
| Unread checks count with no approval at the head (`unread-checks-without-approval`) | `readiness` | `unreadTest`, `readinessTest` | `test` FAIL: both fail, and no other case; 275.6 s |
| A failure at an older checks head counts (`older-checks-failure-counts`) | `readiness` | `readinessTest` | `test` FAIL: `readinessTest` fails, and no other case; 159.0 s |
| A lost event is recorded anyway (`lost-event-recorded`) | `record` | `lostEventNeedsReconcileTest` | `test` FAIL: `lostEventNeedsReconcileTest` fails, with 4 of 80 cases; 187.9 s |
| A failed conflict answer is never asked again (`failed-conflict-never-asked-again`) | `evaluateWith`, the conflict answers a pass asks again | `failedConflictReadTest` | `test` FAIL: `failedConflictReadTest` fails, and no other case; 157.7 s |
| `MERGE_LIMIT = 3` (`merge-limit-three`) | `MERGE_LIMIT` | `mergeLimitTest` | `test` FAIL: `mergeLimitTest` fails, and no other case; 163.0 s |
| The catalog lets a commit conflict with itself (`catalog-self-conflict`) | `CATALOG` | `catalogHasNoSelfConflictTest` | `test` FAIL: `catalogHasNoSelfConflictTest` fails, and no other case; 192.4 s |
| The shared-head rule before the decision (`shared-head-per-member-rule`) | `evaluateHeadIn`, the verdict a shared head gives | `sharedHeadTopEntersTest`, `sharedHeadTest` | `test` FAIL: both fail, with 6 of 80 cases; 156.9 s |

Each patched run exited 1, and `git apply --check -p1` accepts each patch against this revision.

## Results at this revision

These were measured on a development machine with the shared runner and its pinned Quint 0.35.0 and Rust evaluator 0.8.0. A sample is no proof. No TLC run, no Apalache run and no Go replay has run at this revision, so no hold, temporal or fault result of either checker exists yet.
The rows dated 2026-12-05 ran on the files as this change commits them, the selector rows and the `checks` matrices included, on top of `437d58ab53d7928550516416c6ebc5da949450ed`.
The rows dated 2026-12-04 ran before the selector rows were registered, on top of `0c6a51ed12b65d80ccb4539e7e2197ce69e2da3e`.

| Command | Result |
| --- | --- |
| `validate` (2026-12-05) | `manifest: valid (3 models)`. It is no proof: it checks paths, declarations, bounds and that each fault patch applies |
| `run merge-window --depth ci --stage typecheck --jobs 1` (2026-12-05) | `typecheck` PASS, 9.2 s. The 11 original temporal properties and the 17 original faults report NOTRUN, since this stage decides none of them, the same 28 rows as before this registration; exit status 3 |
| `run merge-window --depth ci --stage test --jobs 1` (2026-12-05) | `test` PASS: all 80 cases of `merge_window_test.qnt` at 10,000 samples, seed 6540, 175.9 s. The same 28 NOTRUN rows; exit status 3 |
| `quint typecheck` of `merge_window_deep.qnt`, `merge_window_checks.qnt`, `race_bounds.qnt` and `temporal_scenarios.qnt` (2026-12-05) | each exit status 0 |
| `validate` (2026-12-04) | `manifest: valid (3 models)` |
| `run merge-window --depth ci --stage typecheck --jobs 1` (2026-12-04) | `typecheck` PASS, 6.0 s |
| `run merge-window --depth ci --stage test --jobs 1` (2026-12-04) | `test` PASS: all 80 cases of `merge_window_test.qnt` at 10,000 samples, seed 6540, 110.1 s |
| `run merge-window --depth sim --seed 6540 --samples 2000 --steps 30 --jobs 2` (2026-12-04) | Simulator on `merge_window_full`, 2,000 samples of at most 30 steps. The 12 non-temporal holds: no violation found (one run, 84.5 s). `noRace` and `noRaceInTwoTransitions`: violated, as they must be (7.9 s and 7.3 s). The 8 witnesses: each observed (one run, 23.4 s). Faults caught: `approval-only`, `window-dequeues`, `ignore-conflicts`, `no-queue-hold`, `top-layer-only`, `no-stacks`, `per-layer-rank`, `same-stack-alias`, `no-order-hold`, `no-order-inheritance` and `order-after-entry`, each in 5.9 s to 15.7 s. `unread-as-none`: NOTRUN, no deciding trace in 2,000 samples. The temporal properties and the five faults on them: NOTRUN, since they need TLC. Exit status 3 (a NOTRUN, no failure) |
| `run merge-window --depth sim --seed 6540 --samples 2000 --steps 30 --property queuedConflictNeverFree --jobs 2` (2026-12-04) | `queuedConflictNeverFree`: no violation found (25.1 s). `no-queue-hold`: caught, `queuedConflictNeverFree` was violated (5.1 s). Exit status 0 |

The `job` command prints the Jobs for the exhaustive stage. At `deep`, the Job's deadline is 19,480 seconds: 1,800 for setup plus the 17,680 of the TLC bounds that `validate` counts. At `ci`, the deadline was 241,900 seconds before this registration and is 1,750,510 seconds after it. Either `ci` deadline is above the longest deadline a build namespace admits, so the `ci` exhaustive stage cannot run as one Job with these bounds.

## Measurements of earlier revisions

None of these is a result of this revision. Each was measured at an earlier model revision, mostly in Kubernetes build Jobs, through a runner that this directory no longer carries. They are recorded as the baseline for the rows of "Every original check and where it runs". Seconds are wall-clock seconds of the whole check.

### Fixtures (`merge_window_checks`), TLC

- Before the stack step, with 4 workers and 4 GiB: the combined run of the six safety properties and `noRaceInOneTransition` held over 243,212 distinct states in 79 s. `staleBecomesCurrent` held in 219 s, `holderEventuallyReleased` in 173 s, `readyReachesQueue` in 327 s and `topReachesQueue` in 335 s, each over 243,212 distinct states.
- At the stack step, with 4 workers, 4 GiB and a 1,800-second bound per check:
  - Every hold safety property passed in simulation and in TLC. The seven faults that name one were caught in both, and every violate property and witness gave its trace.
  - `topReachesQueue` failed with a four-state counterexample on `stack-rank` (6,908 distinct states, depth 7, 64 s). This was finding 1.
  - `staleBecomesCurrent`, `holderEventuallyReleased` and `readyReachesQueue` gave no result within 1,800 seconds (473,396, 495,430 and 211,941 distinct states, with 31,684, 15,654 and 57,026 left on the queue). The combined hold run, with 8 workers and 16 GiB, counted 510,119 distinct states in 383 s.
- At the explicit-order step, single-fixture runs:
  - The `order-queued` fixture's safety held over 989,692 distinct states, depth 26, in 8,600 s.
  - The `order-chain` fixture's liveness held over 87,157 distinct states, depth 25, in 6,449 s.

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
  - `init` meets `inductiveInvariant`: holds, 201 s.
  - `inductiveInvariant` implies the six safety properties: holds, 1,096 s.
  - `step` keeps `inductiveInvariant`: no result at 4 hours. Each step part: no result at 2 h 15 min. The `approval-only` control: no result at 2 h 36 min.
  - Every `holdersInvariant` obligation gave no result within 1 h 51 min to 1 h 54 min.
  - Every step check stopped during Apalache's start-state check of conjunct 58 or 59. By its cost, conjunct 59 is the posts lemma's comparison of the posts with `postAll` of the pass's facts. [Inference: Apalache does not print a conjunct's name.]
  - Representations not tried yet, each a change to the proof and not to the statement: a ghost variable holding the last pass's facts; a step obligation per head and per request; a proof of the step obligations outside Apalache, from the same definitions.
- Veil is not a backend of the shared runner. On an earlier version of the model, Veil's symbolic mode refused the model (`an uncertified fold dependency exists is not supported`), and Quint 0.35.0's collector for Veil output (`dist/src/veil.js`) cut a long native counterexample into a run with no result.

### Fault co-violations: the complete historical observation matrix

Each planted fault must violate the one property it names ("Planted faults").
A fault may also break another property that follows from the same change.
M3 requires each such co-violation to be listed with the property and the reason; an unlisted violation, deadlock or checker error fails the run.
The manifest registers this matrix as each fault's `checks` ([the manifest's fields](../README.md#manifest)): an existing hold property, an explicit `simulate` or `exhaustive` stage, and, for a permitted co-violation, its reason, which permits but does not require a second counterexample.
A permitted row that stays clean is reported `not observed`, never a detection.

This is the complete observation universe. Every safety property and `noRaceInOneTransition` was sampled against each fault on the full model (`merge_window_full`), and the temporal properties a fault does not name were checked in TLC on the fixtures or the scenarios named. The seconds are historical, measured at `bce832156ee`; the explicit-order and R25 rows are expected from the source inventory, not measured at this revision (a sampled row is no proof). Every row maps to an actual registered property with its own unpatched baseline, never a README-only alias.

| Fault (primary) | Also violates (tool, seconds) | Reason | Holds (tool) |
| --- | --- | --- | --- |
| `own-push-only` (`staleBecomesCurrent`, `ci` only) | `holderEventuallyReleased` (TLC, fixtures, 18.599); `topReachesQueue` (TLC, fixtures, 18.466) | With no reevaluation, an obsolete holder stays posted, and the top request's post never turns to a pass | The six safety properties and `noRaceInOneTransition` (simulator); `readyReachesQueue` (TLC, fixtures, 32.897) |
| `approval-only` (`holdersReady`, through `holdersReadyAtCi`) | `highestNeverHeld` (simulator, 4.621); `holdersHigher` (simulator, 21.332); `holderEventuallyReleased` (TLC, `failed-holder`, 12.018) | A non-ready approved request can hold the highest-ranked ready request; reading a failed-check request as ready, it judges a shared head at that request's rank and names a holder that does not outrank the member it holds; a holder whose required check failed while its approval stays is named for ever | `entryRespectsCurrent`, `holdersConflict`, `windowNeverDequeues`, `noRaceInOneTransition` (simulator); `staleBecomesCurrent`, `readyReachesQueue` (TLC, `failed-holder`) |
| `window-dequeues` (`windowNeverDequeues`, through `windowNeverDequeuesAtCi`) | `holderEventuallyReleased` (TLC, `queue-only`, 22.678); `staleBecomesCurrent` (TLC, `queue-only`, 15.643) | Removing and readmitting a queue-only-ready holder can keep its held verdict for ever; alternating queued subsets at evaluation can keep every posted snapshot stale | The other five safety properties and `noRaceInOneTransition` (simulator); `readyReachesQueue` (TLC, `queue-only`, 74.410) |
| `unread-as-none` (`entryRespectsCurrent`) | `holdersHigher` (simulator, 4.619); `highestNeverHeld` (simulator, 6.360) | Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request | `holdersReady`, `holdersConflict`, `windowNeverDequeues`, `noRaceInOneTransition` (simulator) |
| `ignore-conflicts` (`holdersConflict`) | none | — | The other five safety properties and `noRaceInOneTransition` (simulator) |
| `shared-head-per-member` (`topReachesQueue`) | `holdersHigher` (simulator, 4.561) | Each request at a shared head keeps its own verdict, so a request below the top is held by one that does not outrank the top | The other five safety properties and `noRaceInOneTransition` (simulator) |
| `no-queue-hold` (`queuedConflictNeverFree`, R25) | `entryRespectsCurrent` (expected, not measured) | The sound rule holds the ready request whose head conflicts with a queued entry (`queueHoldFaultTest`); the faulty rule frees it, so it posts Free and current and is admissible, and `enter` sets `badEntry` because the sound `evaluateHeadIn` of the current facts still holds it | The other five safety properties and `noRaceInOneTransition` (simulator) |
| `no-order-hold` (`orderEntrySafe`) | `entryRespectsCurrent` (expected, not measured) | The sound rule holds the entry the faulty one lets through, so the entry's sticky comparison with the sound verdict also fails | Not measured |
| `no-order-inheritance` (`orderConflictAcyclic`) | `holdersHigher` (expected, not measured) | A holder named without the inherited rank does not outrank the member it holds by the effective ranks the property reads | Not measured |
| `no-order-release` (`orderHolderEventuallyReleased`, `ci` only) | `topReachesQueue` (expected, not measured) | A hold that never lifts keeps the top ready request, whose order the facts have met, out of the queue for ever | Not measured |

`holdersHigher` first required a holder to outrank every top request at a head. With two tied top requests each held by a different holder, that form fails without any fault, and the `ignore-conflicts` sweep found such a state (13.550 s). The property now asks that a holder outrank one of the top requests, and the same run then holds (32.983 s). The simulator's "no violation" rows are sampled evidence, not a proof that a fault has no other effect in the full model.

Each observation is registered in the scope it was measured in:

- "simulator" is the `simulate` stage on the property, which samples the full model (`merge_window_full`) at the `ci` depth.

- "TLC, fixtures" is the `exhaustive` stage on the property, on the twelve fixtures of `merge_window_checks`.

- "TLC, `failed-holder`" and "TLC, `queue-only`" are the `exhaustive` stage on the alias `<p>OnFailedHolder` or `<p>OnQueueOnly`, from that fixture's init and step.

- An expected safety co-violation is registered in `simulate`, the scope of every safety observation, and the expected temporal co-violation of `no-order-release` in `exhaustive` on the fixtures.

Each reason is the matrix's reason, word for word, on every co-violation row of its fault.
The three "Not measured" cells register no must-hold row, and no induction alias is in the matrix.

### Bounds below the archived need, for the runner coordination

Plan v25 asks for bounds with measured margin and, where they cannot fit, a record of the runs that exceed them.
These are that record, routed to the runner coordination (INFRA-6551).
NORESULT is never a pass, so none of these narrows a proof.

| Manifest bound | Row | Archived need |
| --- | --- | --- |
| `deep` fault 300 s | `own-push-only` on `staleBecomesCurrent`, until it became `ci`-only; `own-push-only-deep` now runs it on the full environment at `ci` with 4,820 s | 321 s (30 workers; `deep` runs 8) |
| `deep` fault 300 s | `shared-head-per-member` on `topReachesQueue`, every R5 action | no result at 3,600 s (21.2 M states) |
| `deep` temporal 600 s | the four temporal holds together, K = 1 | 47.9 min (90 workers) |
| `ci` fault 1,800 s (default) on a temporal property | the five original `ci` faults on temporal properties | the `ci` temporal holds carry 12,900 s by the same reasoning |
| `ci` hold group 17,200 s | the full environment's holds, `<p>Deep` (`holds.txt`) | no result at 30 min with 90 workers, and extrapolated not to finish within 350 min on that machine; a hold takes no bound of its own |
| `ci` heap 8 GiB | every Apalache row | the archived Apalache runs used heaps of 12 to 200 GiB, and Apalache's default 4 GiB ran out |
| `ci` limit 5 min | the whole `ci` exhaustive stage | the selector rows alone carry 1,431,210 s of run bounds, below |

The selector rows add these run bounds to the `ci` exhaustive stage, before the transpiles and the `checks` rows:
342,280 s for the 34 Apalache properties;
732,120 s for the 43 TLC properties with bounds of their own;
64,500 s for the five temporal properties at the `ci` temporal bound;
3,600 s for the two witnesses at the default;
86,000 s for the five hold groups the selector holds add;
and 202,710 s for the 20 selector faults.
That is 1,431,210 s, beside the 240,100 s of the stage's runs and transpiles before this registration.
At this revision, `job merge-window --depth ci --stage exhaustive` sets the Job's deadline to 1,750,510 seconds, where it set 241,900 before.
`validate` holds only the `deep` depth to its 350-minute budget, and counts 17,680 s there.
It refused 22,080 s there while own-push-only and no-order-release ran at `deep` with their exhaustive observations ("How the shared runner runs this model"); that refusal is why those faults now run at `ci` alone, with no bound lowered.

The manifest accepts `properties[].timeout` and `faults[].timeout`, so the `deep` budget could be divided by measured need within the same 21,000 s.
That reallocation is a budget change that belongs with the runner coordination, and this registration cuts no bound to fit a budget.
