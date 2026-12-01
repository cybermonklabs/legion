# Merge-window model

This Quint model separates the rule for a merge-window verdict from the evaluator that posts it. The evaluator computes from the facts Dispatch has recorded, which can lack a lost GitHub event, and a posted verdict can be stale. Safety is checked against **every current posted verdict**: a post whose recorded facts equal the window's inputs as they are. The accepted race deliberately ignores that observation boundary.

This is a design model, not a proof of the Go implementation. No Quint property has a binding Go test yet. The verdict replay and the sequence replay against Go in the window's package, whose four tests the manifest entry names as Go properties of their own ("Manifest entry"), are separate work, not part of this change; this document claims no result of theirs. Stacks are in the model since the stack step (the model's spec, R8): the rule reads every layer one merge lands, the environment can restack a pull request, and GitHub's stack merge requirements bound admission. The native stack step adds the native-stack inheritance decision (the window's spec, R7, version 19): a ready upper layer lends its rank to each open lower layer it still needs, also when the lower layer is requested alone, and a pull request at a layer's head imports no holder from that layer's stack ("Stacks", below). The models pipeline is not on `main` yet, so its manifest entry for this model is the fenced block at the end of this document, in the pipeline's manifest format without its `owner` ("Manifest entry").

The explicit merge order step adds Dispatch's `merge_after` relation and its effective delivery rank (the model's spec, R13; the window's spec, R16 to R18, version 20; the explicit-order decision): a check holds every request that can use it until each explicit predecessor has completed its merge, a ready dependent raises each unfinished predecessor's effective rank through every unfinished link, and a queued request keeps its success while the check reports the order it cannot enforce ("Explicit merge order", below). An explicit order is a record between two issues; it is not a native stack dependency, and the two are read from different facts.

A model comment `plan-window:N` cites line N of the window plan at version 6, the plan whose rule the model follows. The window plan and the other records this document names (the window's spec, the model's spec and verification plan, the merge-order spec and plan, the models pipeline's spec and plan, the decisions and the findings report) are design records kept outside this repository.

## Files and tools

- `merge_window.qnt`: records, pure definitions, environment and system actions, properties, and fairness controls, over two constants: the instance's requests `PRS` and heads `HEADS`. Its `init` and `step` are the full model. `step` is `stepWith(true)`; `stepWith(false)` is the same step without the four explicit merge order events (`environmentWith(false)`), the projection the window's conflict-only replay samples (`conflictOnlyWindow` beside `TestVerdictAgreesWithTheModel`), so a non-order action added to the environment is in both. Every other module instantiates it.
- `merge_window_checks.qnt`: two of the pipeline's modules, on requests 1 to 4 and heads 1 to 8. `merge_window_full` is the full model with a transition counter, which the simulator samples. `merge_window_checks` is TLC's at the `ci` depth: twelve fixed starting states chosen at init, each with one environment action, one for each property or planted fault the others cannot reach; its `stackInit` starts from the four stack fixtures alone (`stack-run`, `stack-rank`, `stack-unready`, `shared-layer`) and its `orderInit` from the three explicit-order fixtures alone (`order-cycle`, `order-chain`, `order-queued`). Each module names the properties of `merge_window.qnt`, so both tools check one text, and each adds the race's two length bounds.
- `merge_window_deep.qnt`: the full environment, `merge_window_deep`: every environment action of R5 with its bound and the one lost event, on requests 1, 2 and 4 and heads 1 to 6, with GitHub's merge queue taken by its effects ("The deep module", below). It names every property of `merge_window.qnt` and adds the race's length bounds, the bounded steps `stepWithin(K)`, the step's six parts, and the two inductive invariants with their Apalache starts. It is not in the manifest: no run of its exhaustive check has finished (below).
- `merge_window_test.qnt`: 74 declared executable cases for rank, readiness, unread facts, shared heads, native stacks, explicit merge order and queue reads. They include the saved native-stack failures, the inheritance-disabled three-request cycle, an impossible shared-head order beside an enforceable order, queued success with Held and Not judged aliases, queue-departure reenforcement, dominated-rank uncertainty with higher/incomparable controls, and the original lost-enqueue race. A case count is not a result; each revision needs its own run.
- `faults/`: fifteen planted faults, each a repository-root `-p1` diff that changes only the evaluator's call. Definitions used by the properties do not change. Five are the spec's (R4); `shared-head-per-member` restores the shared-head rule from before the decision, as the control that must deadlock; `per-layer-rank` restores the stack rule from before the run-rank decision; `top-layer-only` is R8's mutant that judges only the top layer; `no-stacks` reads no stack at all, the control for the layers' noninteraction; `no-inheritance` restores the rank rule from before the native-stack inheritance decision, in which a lower layer keeps its own rank, and `same-stack-alias` the shared-head rule from before R7 version 19, in which a pull request at a layer's head imports a holder from that layer's stack: each must reproduce its saved failure. The explicit-order step adds four (R13): `no-order-hold` drops the order hold and keeps the inheritance, `no-order-inheritance` keeps the hold and lends no rank, `order-after-entry` applies an order to work that already entered, and `no-order-release` reads no predecessor's merge as completed.
- `race_bounds.qnt`: bounds **all** transitions of the full model: the race's minimality there, and a bounded exhaustive check of the safety properties. Its terminal state stutters. It is not in the manifest, because the pipeline checks every property in one exhaustive module.
- `temporal_scenarios.qnt`: two four-request fixtures that show the temporal co-violations of the approval-only and window-dequeues faults. They are not in the manifest.
- `traces/accepted-race.itf.json`: the canonical two-transition lost-enqueue trace in Informal Trace Format (ITF), using `merge_window_full::W::state` and `transitions`. Regenerate its typed state from `merge_window_full::lostEnqueueStep`, not from a seed whose action selection changes when the environment grows; the command and assertions are under "Definition controls". `traces/accepted-race-original.itf.json` preserves the historical bytes, source metadata, `enterAny` actions and choices as an archival control, not a current-schema replay input.
- `runs/`: the scripts that produced the results below outside the pipeline. `run-checks.sh` fetches the pipeline's commit (`PIPE`) and the model's (`MODEL`) from the public repository, installs the pinned tools with `models.py tools --java`, and runs each line `label|fault|flags` of `CHECKS` as `quint verify` on `MAIN` and `MODULE` with TLC (`WORKERS`, `HEAP`) or Apalache (`BACKEND=apalache`, `HEAP` as its JVM heap), each within `BOUND` seconds; it prints each run's result lines and its whole log gzipped in base64. `read-results.py` reads those logs with the pipeline's own verdict functions. `run-pipeline.sh` adds this README's manifest entry to the pipeline's checkout and runs `models.py validate` and `run`. `fault-sim.sh` applies each planted fault of `CHECKS` (lines `fault|property`) to a scratch copy of the model and reports whether the simulator refutes the named property; it writes nothing in this directory. `checks/` holds the check lists: `merge_window_deep.qnt` for all but `ci-states`, `stack-native` and `order` (`merge_window_checks.qnt`, the second from `stackInit` and the third from `orderInit`), `race` (`race_bounds.qnt`) and `scenarios` (`temporal_scenarios.qnt`). Any container image with Debian's APT runs them, for example as a Kubernetes Job.

The tools are Quint **0.35.0**, its Rust evaluator **v0.8.0**, and TLC as Quint's TLC backend runs it: `tlc2.TLC` from the `apalache.jar` of Apalache **0.62.4**. Quint 0.35.0 names that release itself (`DEFAULT_APALACHE_VERSION_TAG = '0.62.4'`, `dist/src/apalache.js`), and `findApalacheJar` (`dist/src/tlc.js`) reads `QUINT_HOME/apalache-dist-0.62.4/apalache/lib/apalache.jar`. Quint downloads both the evaluator and Apalache with no checksum, so both were placed in advance after a checksum:

| Archive | SHA-256 | Placed at |
| --- | --- | --- |
| `quint_evaluator-x86_64-unknown-linux-gnu.tar.gz` | `774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51` | `QUINT_HOME/rust-evaluator-v0.8.0/` |
| `apalache.tgz` of Apalache v0.62.4 (GitHub's release-asset digest) | `8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2` | `QUINT_HOME/apalache-dist-0.62.4/` |

This round's results come from the pipeline's own pinned tools: `python3 tests/models/models.py tools --java` of the models pipeline's branch at `0c9f935f55d` checks each archive against its pin and installs Quint, the evaluator and Apalache with the Temurin JRE 21.0.13.1. TLC ran with them in Kubernetes build Jobs (below), which fetch both commits from the public repository. A run that its bound stops has no result and is never a pass.

```sh
export MODELS_TOOLS_DIR=$(mktemp -d)
python3 tests/models/models.py tools --java   # prints QUINT, QUINT_HOME, JAVA_HOME and APALACHE_VERSION
```

Veil is not a backend of the models pipeline (the models pipeline's spec, Decisions). No result in this document comes from Veil, and Veil was not run on this version of the model. Its two gaps, measured on the previous version, stay recorded as Veil's own: its symbolic mode refused the model (`an uncertified fold dependency exists is not supported`), and Quint 0.35.0's collector for Veil output (`dist/src/veil.js`) cut a long native counterexample into a run with no result.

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

`judge` follows plan-window's `Evaluate` steps 3 to 5 (plan-window:399-405) with every trunk `main`. A request Q counts against P when it is ready (a holder) or its readiness has an unread fact, it is at another head, and one of its effective ranks is above every rank P's change is compared at, or a rank is unknown ("Stacks", below; outside a stack each side has one rank, its own). A conflict answer names a holder, an unknown rank, or the state of an unread Q. A missing answer names the state of an unread Q and the conflict for any other Q. `state.posted` is keyed by head and keeps both the verdict and the complete `Facts` used for it. All eight bounded heads are checked for current posted verdicts.

`evaluateHead` follows R6 as the window's spec version 15 states it: the decision on the model's shared-head deadlock. A head that several pull requests share is judged once, at the rank of the highest-ranked ready pull request at it (`topsAt`, by effective rank: a lower layer's own rank and the ranks its upper layers lend it); it is held only by a ready pull request ranked above that one, and every pull request at the head shows that verdict, a queued one keeping Queued. When none at the head is ready, each keeps its own verdict, and the head fails when one is Held or Not judged. Two top requests can tie (equal priority in different projects); then the head is judged at each and is held only when every top request is held, the reading that the decided property "the top ready pull request reaches the queue" (`topReachesQueue`) requires. The rule before the decision stays as `evaluateHeadWith(..., perMember = true)`, the control that must deadlock. Under R7 (version 19) no subject's verdict, and so no head's, is held by a stack mate of another open pull request at its head ("Stacks", below).

### The window's inputs, Dispatch's records and a lost event

`state.facts` is the window's inputs as they are: GitHub's facts, Dispatch's own ranks and issue links, and Dispatch's failed reads. `state.recorded` is what Dispatch holds and the evaluator reads. A GitHub event is delivered or lost:

- Delivered, an event writes its own fact into `recorded` and wakes the evaluator (plan-window:113, 282-287). A delivered queue move also includes a successful authoritative read of the entire queue: entry, landing, group ejection and a person's removal replace every recorded membership bit through `readQueueMembership`.
- Lost, it writes nothing and wakes nothing. A later unrelated event carries no lost fact. A successful queue read repairs lost membership only, never an unrelated approval, head, check, stack, rank, order or completion. The reconcile reads the other facts.

Rank and issue-link changes are Dispatch's own records (`api.EventsChannel`, plan-window:44), and a failed read is Dispatch's own write, so neither can be lost. `reconcile` stands for the window reconcile and the delivery reconcile's head pass (`delivery/reconcile.go`, `reconcilePullRequestHeads`): it records GitHub's facts, clears the unread entries its reads cover, and schedules an evaluation. It is enabled while Dispatch's records differ from the inputs or an unread entry stands.

The evaluator posts from `recorded`. A post made on records that lack a lost event is never current, so the properties do not read it, and `staleBecomesCurrent` requires the reconcile and a later evaluation to replace it.

A failed read marks a request's rank or issue link, its `reviews` or `checks`, or the conflict answer for the pair the evaluator asks: the heads Dispatch holds for request n and another request q. A pass asks every needed conflict question again (plan-window:409): the pass after a failed answer reads it again, and that answer no longer fails. A pass that posts with a failed answer schedules the next pass.

An explicitly failed queue read is not represented separately from the queued Boolean. The model therefore does not prove the production guard `Queued && !UnreadQueue`: tagged-unread membership must not authorize a new success, but a lost dequeue is an older recorded snapshot, not a failed read. The evaluator still reads only `recorded`; it does not look through a lost event into external reality. `queueReadClearsLostDepartureTest` covers replacement of that stale membership on the next successful full queue read.

Computation and posting are one atomic model step. Overlapping passes, partial write failures, and reordered responses inside a pass are not modeled.

### The queue

The external queue builds consecutive prefix groups in order, with independent group results and at most `BUILD_LIMIT = 3` groups. GitHub merges the front of a passed group, at most `MERGE_LIMIT = 2` requests: a passed group of three lands two and leaves the third queued, and the groups are rebuilt. A failed or timed-out group ejects its final request. Queue changes invalidate built groups. A queue exit records both its members and its cause: landed, closed, group failed, group timed out, head pushed, or removed by a person. Evaluation's no-removal observation compares the queue before and after that firing step; it does not trust a persistent exit-cause label.

### Stacks

A stack is a run of layers that one merge lands (the window's spec, R7). Each pull request carries the code's fields: its head branch `headRef`, its base branch `baseRef`, the stack number `stack` (0 for no stack) and `stackKnown`, which says the stack was read at that head and base. The one repository's default branch, `main`, is every stack's trunk here.

- **Trunk** (`trunkOf`, `trunkKnown`; plan-window:399, `Evaluate` step 1). A stack read at the head and base gives its trunk; a read that found no stack gives the pull request's own base, so a pull request based on another branch with a known empty stack is no subject and holds nothing; a stack that was not read leaves the trunk unknown unless the base is the default branch. A pull request whose trunk is unknown is still a subject, and its verdict is Not judged with the unread fact `stack`.
- **The landing run** (`chainOf`, `layerOn`; plan-window:400, step 2). The walk steps down by base branch to the trunk and answers the layers bottom first. It breaks where a step finds no open pull request (a closed lower layer, or a base branch no open pull request heads), finds two open pull requests on that head branch (an ambiguous branch, which the code steps onto neither), or returns to a layer it already walked, and a broken chain is Not judged. The walk steps onto open rows only, as `ReadWindow` reads them (plan-window:138). PRS bounds the walk, so a chain of more layers than the instance has stands for the code's cap of 30.
- **One stack** (`sameStack`; Decision 16). Two pull requests are in one stack when they share a stack read at both their heads, or one's chain reaches the other, so a lower layer needs no stack fact of its own. Neither counts against the other, whichever way they conflict.
- **Inheritance** (`lendersOf`, `effFrom`, `stackRunValid`; R7). A lower layer takes its own rank and each ready upper layer's effective rank while the validated run still needs it. Validation requires a whole chain, the upper's stack read at its head and base, no layer read in another stack, and readiness on the default trunk. A lower layer needs no stack read of its own. `maximalRanks` removes only known strictly dominated members: equal ranks, incomparable equal-priority project-board ranks and unread ranks survive. Readiness or stack changes recompute inheritance; no board place is written.
- **The run's rank** (`runRanksWith`, `judgeWith`; R7). Each layer's change is compared at the maximal union of its ready layers' effective ranks; with no ready layer, each change uses its own layer's effective ranks. A lower layer requested alone inherits from ready upper layers too, so its own check cannot block the ready run above it. Conflict holders must rank above every member; no project board or member is selected by map order.
- **A shared head that a layer joins** (`judgeWith`, `stackMates`, `openAt`; R7 version 19). A subject is not held by a stack mate of another open pull request at its head, a subject or not: a merge of the head lands that pull request, which the mate's stack lands as one of its layers. Stack mates are read now: one stack read at both heads, or one's valid run (`stackRunValid`) that lands the other. A stack that was not read, a broken chain, or a layer read in another stack takes no holder out, so it gives no new success (R8); `oneStack`, which also reads a broken chain's reach, still keeps a subject's own stack out of its verdict. Every other holder stays and is named. The window's evaluator (`joinsStack`, `stackMates` and `stackRun` in `window.go`, as its lane reports them at `0e833dc7`) reads the same facts.
- **A stack's merge** (`layerMergeable`, `runMergeable`, `admissible`). GitHub merges a layer only when it and every layer below it meet the stack base's rules — open, not a draft, approved or queued, no failed required check, a linear chain — and it adds the whole run to the queue in order; a pull request that leaves the queue other than by landing takes every queued layer above it out; a layer that lands rebases the layer above it onto the trunk (docs.github.com/en/pull-requests/reference/stacked-pull-requests, "Merge requirements", "Merging through a merge queue" and "Rebasing", read 2026-11-30). The window's own check is one of the required checks GitHub reads for every layer once the window's task T7 makes it required (plan-window Decision 15), so `admissible` asks that every layer's head carry a passing posted verdict. `REQUIRED` never holds the window's own check (plan-window Decision 5), so the window cannot satisfy `runMergeable` by holding a layer, and `topEnters` keeps its premise free of the window's own verdict.
- **A restack** (`restack`). An open pull request that is not queued changes its base branch and its stack, at most once per behavior: GitHub's `pr edited` and the `stack` object each `pr` envelope of a stacked pull request carries (plan-window:285-286). So the unrestricted model reaches stacks from a start that has none, and `merge_window_full` and `merge_window_deep` check every property over behaviors with stacks.

What the model leaves out here, each a named gap: a stack whose trunk is not the default branch (its layers are no subjects and hold nothing, which the model does not exercise); the conflict answer's dependence on the layer below (`Below` in `ConflictKey`), since the model's answers are a directional relation over heads alone and are chosen freely from the catalog; the new head a rebase writes, which the model does not change; GitHub's allowance for a merge group to exceed its size by half to keep a stack together, so the model may land a prefix of a run and rebase the rest; a base change of a queued pull request; and two open pull requests on one head branch and a layer read in another stack, which `layerOn` and `stackRunValid` answer as the code does but which no action of the model reaches, since its head branches are fixed and distinct and its stack numbers are 0 and 1 (only `stackAmbiguousBranchBreaksTheChainTest` and `nativeStackOtherStackLendsNothingTest` reach them). Explicit merge order is the section below.

### Explicit merge order

An explicit merge order is Dispatch's own `merge_after` record between two issues (the merge-order spec, R1). It is not a native stack dependency: a stack is read from head and base branches, an order from the relation, and the rule reads the two apart. `Facts` carries the relation `mergeAfter` as pairs (dependent issue, predecessor issue), `ordersKnown`, the issues whose merge work has completed (`complete`) and the issues whose completion could not be read (`completionUnread`). A verdict keeps its conflict holders (`holders`, pull requests) apart from its order holders (`orderHolders`, each a predecessor's issue with the reason the check names), and lists in `unenforced` each predecessor whose order the check cannot enforce while a request at its head stays queued. The rule follows the evaluator's contract in the merge-order plan, "Snapshot input and transitive rank inheritance" (steps 1 to 7) and "Approved queued-work rule and its limit", so the model and the evaluator read one text.

- **The check unit** (`unitAt`, `unitOrders`; R18). One check authorizes every open pull request at its head and, for a stack member, the landing run its merge lands. Its orders are the orders of every request of that unit, so a stack run applies the orders of every layer it would land, one unfinished predecessor holds the combined check even when another request at the head has none, and a shorter run, which uses another head's check, does not take the longer run's orders.
- **The hold** (`orderPartWith`, `orderReason`; R16). Before entry, each predecessor of the check that has not completed its merge holds every request of the check that is not queued, ready or not, and the verdict names it with its reason: `unenforceable` when an open request of that predecessor is at the same head, so the two cannot enter separately; `separate_entry` when it is a layer of a run the check would land, so a shorter run can enter first and the same entry cannot satisfy it; `order_pending` otherwise. An order holds even the top ready request or stack run.
- **Completion** (`complete`; contract, "Completion source"). Only a completed merge releases a hold. Closing the predecessor without a merge, losing its readiness and landing one of its pull requests while its merge work goes on release nothing, and an issue can complete while a pull request of it is still open. The model takes completion as an environment event, since Dispatch's attribution decides it.
- **Inheritance** (`orderRound`, `orderRecv`, `effectiveRanksWith`; R17). Each waiting check unit lends its ready requests' effective ranks to each pending predecessor. Each issue passes received ranks through pending links of its own and of the checks its open requests use, including its own shorter stack run, never a longer run above it. Native and explicit-order inheritance compose. `ORDER_ROUNDS` bounds the fixpoint over four issue keys, with `orderFixpointTest` checking a further round on the chain fixture. Effective ranks keep only known undominated members; equal and incomparable ranks remain, and own rank never falls.
- **Unread facts** (`orderBlind`, contract step 6). Compute optimistic and pessimistic ranks, normalize both, and add unread `order` only where those effective sets differ. An extra strictly dominated lender cannot turn a known conflict into Not judged; a higher or incomparable lender still can. Unread relations or a waiting unit's unread order blind the pass. An entirely unqueued head gains no success from that uncertainty; the queued-stay exception preserves its diagnostics.
- **Work already queued** (R4, R18). A queued member keeps Queued and its one shared check stays successful, including when an unqueued alias remains Held for a known conflict or Not judged on an unread fact. Those member diagnostics remain visible. Known unfinished orders appear in the alias's `unenforced`, not `orderHolders`; unread orders remain unread diagnostics. When the queued member leaves, the current conflict and order holds become enforceable again. `queuedWorkPreserved` asserts the actual shared conclusion, and `queuedSharedConclusionPropertyControlTest` makes a false conclusion fail that property even with a real conflict holder.
- **The waits of one snapshot** (`waitsOf`, `orderConflictAcyclic`; R13). Ready requests wait for conflict holders; subjects wait for open requests of enforceable order holders. An `unenforceable` holder stays in the verdict and keeps an entirely unqueued head failed, but is diagnostic, not a graph edge. Enforceable waits beside it remain. The inheritance-disabled three-request ring stays a failure control.

What the model leaves out here, each a named gap: the peer repositories of the contract (`Snapshot.Peers`), since the model has one repository, so a dependent that lends rank from another repository is not exercised; the rules observation and its coverage (`RulesObservation`, `CoverageOf`), which decide whether an order may be written and enforced at all, and the `coverage_lost` notice with it; the issue tree's own waits (a parent's merge after its children, the lifecycle cycles the storage refuses), of which the model keeps only the refusal of a self-order and of a cycle in `addOrder`; the sequence numbers of the relation and of a completion (`MergeOrder.Sequence`, `IssueMergeCompletion.Sequence`), since the model reads one snapshot; the reason strings and the summary text a held line renders; and a merge group's heads, which get success at once and which the model does not judge for order.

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
| Push; approval; dismissal; check result; rank change; issue-link change; close; reopen; failed read; person's removal; external main advance; base or stack change | Each at most once per behavior, across all requests |
| Lost event | At most one per behavior, on any GitHub event: a review, a settlement, a push, a close, a reopen, a push to main, an entry, a landing, an ejection or a person's removal |
| Passed group results | Not counted. A built group passes at most once, and groups are built again only after a queue change (an entry, a landing, an ejection, a push, a close or a person's removal), of which a behavior has finitely many |
| Failed / timed-out group results | At most one of each per behavior |
| Base branches and stacks | `main` and the four head branches; stack 0 (none) or 1 |
| Explicit merge order | The four issue keys of the instance; at most one order recorded and at most one issue's merge completed per behavior; an order on the issue itself or one that closes a cycle is refused, as Dispatch's storage refuses it |
| All environment actions together | At most 17 per behavior, the sum of the per-kind bounds. Each earlier bound is the one the stack step had; the explicit-order step adds the two actions of the row above, so the sum grows by two |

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
| `orderHolderEventuallyReleased` | `orderHolderWithoutEvaluator` removes `evaluate` |

`holderEventuallyReleased` is stated for held request 4 and holder 2. If holder 2 remains unready, a later posted verdict must stop naming it. A merge or close makes a request unready. If holder 2 becomes ready again before another verdict, the window judges the current facts instead of publishing a verdict for the lapse.
`readyReachesQueue` checks each request and observes actual queue membership, not a history flag saying it entered once before. `topReachesQueue` checks each request: one that is ready with no ready request ranked strictly above it, whose run GitHub would merge and whose explicit order is met, reaches the queue, unless it stops being that first. An unfinished predecessor can hold even that request, and `orderHolderEventuallyReleased` checks that hold instead. Once an issue's merge work has completed, no posted verdict names it as an order holder. Each temporal property's body (`staleSettles`, `readyEnters`, `holderReleased`, `topEnters`, `orderHolderReleased`) is written once in `merge_window.qnt`, and each module runs it under its own fairness.

### The deep module

`merge_window_deep` is the full environment for TLC: every environment action of R5 with its per-behavior bound and the one lost event, with the evaluator, the reconcile, every request's merger, the queue and the stutter. It instantiates `merge_window` and names its properties, so a planted fault patches the call it runs, and each property reads the same definitions as in the simulator's module. It reduces the state in three ways, and none loses a behavior that a property reads:

- **Three requests: 1, 2 and 4.** R3 allows 3 to 4. These three keep both assigned priorities (1 at P0; 2 and 4 at P1), a ready holder above a held subject that conflicts with it (2 over 4, the pair that `holderEventuallyReleased` names), the race (1 enters and its `enqueued` event is lost, then 2 enters on its stale Free post), and the shared-head deadlock of the old rule (main moves so that every pair of distinct heads conflicts, 1 moves to P1 at board rank V between 2 and 4 and is approved, 4 is pushed onto 2's head). Project B is reached by a change of issue link. Head 3 stays as a head with no request and its initial conflict answer (3, 2).
- **Heads 1 to 6.** Head 5 is the older head of the approvals of 1 and 4, so a push there brings an approval to the head. Heads 6, 7 and 8 carry no request, no approval and no initial conflict answer, and every catalog answer treats them alike (no edge, or an edge with every other head). A behavior pushes at most once, so it reaches at most one of them, and a behavior that pushes to 7 or 8 is the behavior that pushes to 6 with the head renamed: every property reads a head only through the requests at it, and a post for a head with no subject is the same canonical post. No such symmetry holds among the requests: each starts with its own rank, approval and conflicts.
- **GitHub's merge queue by its effects.** In the full model a group is built, gets its result and is merged or ejected in separate steps. With three requests every prefix group fits under `BUILD_LIMIT = 3`, so the effects that group steps can have on the queue are exactly these: the first request lands, the first two land (`MERGE_LIMIT = 2` binds on a group of three), or the request at any place is ejected for a failed or a timed-out group, at most one of each per behavior. The deep module takes each effect as one step, `queueResult`, through the same `landing` and `ejection` as the full model, with the same loss and budgets. What the group steps add in between is read by no property: the groups themselves, and the evaluator wake of each group result. A wake changes nothing when no pass is already pending: Dispatch's records are then those of the last pass, which posted the verdicts a new pass would post. Only under the planted fault `window-dequeues` would that pass remove a queued request, which an entry's own pass reaches anyway.

The deep module reaches stacks the same way the full model does, through the restack event: a pull request takes another's head branch as its base, and the two then land as one run. Its base branches are `main` and the four head branches of the unrestricted instance, so a base of `p3`, whose pull request the deep instance leaves out, is a base branch no open pull request heads — a broken chain, which the code answers with the unread fact `the stack of #P`. Its typing lemma holds the stack fields, and both Apalache starts choose them.

A present post keeps its full copy of the facts. `current` compares them with the inputs, and a stale post's facts decide whether it becomes current again (a close and a reopen restore the facts), so a smaller record would change which posts the safety properties read.

## Properties and implementation boundary

All rows below are **design-only**: their binding Go test is **none** in this change. `TestVerdictAgreesWithTheModel` is the intended later binding for pure verdicts. `TestWindowSequenceAgreesWithTheModel` and `TestCapturedTraceIsAcceptedByTheModel` are the intended later bindings for action sequences and effects. Those tests and `TestConflictOnlySampleTakesEveryNonOrderEvent` are separate work for the window's package, not part of this change, and the manifest entry names each as a Go property of its own; no result of theirs is claimed here.

| Property and kind | Modeled observation | Production function or boundary | Assumptions |
| --- | --- | --- | --- |
| `entryRespectsCurrent` — hold | Sticky entry-time observation: a current passing posted verdict agrees with `evaluateHead` on the window's inputs | `Evaluate`; the merger's reading of the head's check run | Recorded facts equal the inputs; GitHub admission assumptions above |
| `holdersReady` — hold | Every named holder in every current post satisfies `ready` | `Ready`, `Evaluate` | Same complete facts and required-check set |
| `holdersHigher` — hold | Every named holder has an effective rank (its own, or one a ready upper layer lends it) strictly above every rank of a set the verdict was judged at: the run ranks of one of the head's top ready requests, or, when none at the head is ready, those of the member's run, or with no ready layer in that run the effective ranks of one of its layers (`holderHigher`) | `CompareRank`, `Evaluate` | Resolved priority and own-project board order are the inputs |
| `holdersConflict` — hold | Every named holder receives the directional conflict edge from a layer that the merge of the pull request the verdict was judged for lands: its own head outside a stack | `Needed`, `Evaluate`, conflict-worker answer boundary | Worker answers are correct for the base and heads; an answer does not depend on the layer below |
| `highestNeverHeld` — hold | A pull request that holds others and that no such pull request ranks strictly above by effective rank (`topIn`) has no conflict holder; an unfinished explicit predecessor can still hold it (R6, version 20), which `orderEntrySafe` and `orderHolderEventuallyReleased` check | `Ready`, `CompareRank`, `Evaluate` | Ties across projects are not strict precedence; a ready pull request on another trunk holds nobody |
| `windowNeverDequeues` — hold | No evaluation step removes a queue member, whatever exit cause it records | Evaluator posting boundary; queue entry/exit handling | GitHub and a person's removals remain external actions |
| `stackNeverHoldsItself` — hold | Every holder is outside the stack of a pull request the verdict was judged for (R7), and (R7 version 19) is a stack mate, by facts read now, of no open pull request at the head (`holderOutsideStacks`) | `Evaluate` steps 2 to 4, R6's shared verdict | `oneStack` reads a stack fact at both heads or a chain's reach; `stackMates` only a stack read at both heads or a valid run (`stackRunValid`) |
| `orderEntrySafe` — hold | Sticky entry-time observation: no request entered at a head whose post was current, where no request was queued and a predecessor of that head's check had not completed its merge (`orderEntryUnsafe`, on the entry step) | `Evaluate`'s order rule; `LoadMergeOrderInputs`; the merger's reading of the check run | Recorded facts equal the inputs; completion comes from Dispatch's attribution; the queued-work limit of R18 is the approved exception |
| `orderConflictAcyclic` — hold | On one current snapshot, combined enforceable order waits and conflict waits (`waitsOf`) contain no cycle | `EffectiveRanks`, `CompareEffective`, `Evaluate` | `unenforceable` remains a held diagnostic, not a wait; an unready subject has no conflict wait |
| `queuedWorkPreserved` — hold | Every current head with a queued member has a successful shared check; queued members keep Queued and no member carries an order holder | `Evaluate`'s order rule and shared conclusion; queue entry handling | Unqueued aliases retain Held/Not judged diagnostics and known unenforced orders; a lost event can leave a non-current post |
| `staleBecomesCurrent` — hold, temporal | The inputs eventually have a matching posted snapshot | Event intake, the reconcile passes and the evaluator | Finite environment and stated fairness |
| `holderEventuallyReleased` — hold, temporal | A later verdict stops naming holder 2 if it remains unready | `Ready`, `Evaluate`, evaluator and reconcile passes | Finite environment and stated fairness, including queue results |
| `readyReachesQueue` — hold, temporal | A request that stays ready and admissible cannot stay outside the queue forever | Merger's entry boundary | Finite environment and stated fairness |
| `topReachesQueue` — hold, temporal | The top ready request by effective rank, whose run GitHub would merge apart from the window's own check and whose explicit order is met, reaches the queue (R6, spec version 15; R7) | `Evaluate` at a shared head and over a landing run; merger's entry boundary | Finite environment and stated fairness. Violated under the rules before the decisions: `no-inheritance` (finding 1) and `same-stack-alias` (finding 2) |
| `orderHolderEventuallyReleased` — hold, temporal | Once a predecessor's merge work has completed, no posted verdict names it as an order holder | `Evaluate`'s order rule, the completion read, evaluator and reconcile passes | Finite environment and stated fairness. A close without a merge and a lost readiness complete nothing |
| `noRace` — violate | Entry is checked against the inputs regardless of the posted snapshot | Gap between evaluator posting and merger entry | The accepted stale-post race is permitted |
| `noRaceInOneTransition` — hold | No race within one transition: the race's minimality | Gap between evaluator posting and merger entry | A transition counter that saturates at 3 |
| `noRaceInTwoTransitions` — violate | A race within two transitions: the race's length is two | Gap between evaluator posting and merger entry | The same counter |
| `someEntered` — witness | An actual entry transition occurred | Merger's entry boundary | Same admission abstraction |
| `someHeld` — witness | An evaluator posted a held member | `Evaluate`, posting pass | Same rank, readiness, and conflict definitions |
| `someFreed` — witness | An evaluator ceased to name holders for a previously held member | `Evaluate`, posting pass | Same definitions and scheduled evaluation |
| `someLanded` — witness | A queue transition marked a request landed | External GitHub merge queue | A group may pass and merge |
| `someStackLanded` — witness | One merge landed a run of layers | External GitHub merge queue | A merge group may hold a whole run |
| `someStackHeld` — witness | An evaluator posted a held member whose merge lands more than one layer | `Evaluate` over a landing run | Same rank, readiness and conflict definitions |
| `someOrderHeld` — witness | A current post holds a member for an unfinished explicit predecessor | `Evaluate`'s order rule | Same order and completion facts |
| `someOrderReleased` — witness | A current post frees a member of a check whose explicit predecessor has completed its merge | `Evaluate`'s order rule, the completion read | Same order and completion facts |

### Record coverage and gaps

The modeled package is `packages/envoy/internal/dispatch/mergewindow`. The named Go interfaces below are the intended binding contract, not a claim that this change supplies that package.

- `DeliveryRank`: all comparison inputs are present. `Priority *int` is represented by assigned values plus sentinel 5; string board ranks are restricted to the finite ordered alphabet above. Parent inheritance and database resolution are outside the model: the input is already resolved.
- `PullRequest`: number, head, facts/checks head, head/base refs, draft, queue membership, approval commits, carried approvals, failed checks, stack membership/knowledge, rank, and unread facts are present. Reviewer identities and multiple equivalent approvals are projected to a set of approved commits. Required-check names are projected to one representative failure bit. Pending and completed-success results are indistinguishable to `Ready`; non-window requirements beyond the stack base's rules are assumed satisfied at queue admission. A stack is its number and whether it was read, with the default branch as every trunk, and a refused stack read is the unread fact `stack`; the unread entry `queue` is not modeled. A stack is `StackPlace` (number and trunk) in the code, so equal stack numbers here are equal places. The code keeps a failed stack read as `StackKnown` with the earlier stack and `stack` in `Unread`, as the window's evaluator lane reports it (`delivery/window_reconcile.go`); a replay maps that row to `stackKnown = false` here. At `090dcd0092e9` the code's `trunkOf` and `holder` still read that stale stack, where this model makes the pull request an unread holder: a difference the conformance test must name until the code changes.
- `Snapshot`: one repository and default branch `main` are fixed. Base SHA is a symbolic version, pull requests are the map above, and merge groups are explicit external queue state. The 15-minute rule that makes the whole repository unread after failed reconciles (plan-window Decision 8), the actual required-check configuration, and repository discovery are not modeled.
- `ConflictKey` / `Answers`: base and directional head pairs are represented; `Below`, the head of the layer under the change, is not: the model's answer for a layer does not depend on what lies below it, and a stack's questions read the same relation. Answers come from a finite catalog: initial directional edges, no edges, or every pair of distinct heads. A pushed new head changes only its incident edges. Computing these answers with Git, squash construction, conflicts with main, worker method versions, caches, and transport are gaps; the conflict worker's own tests must cover them.
- `PullRequestVerdict` / `Holder`: kind, request number, holder numbers, unread reasons, order holders with their reason and the predecessors a check cannot enforce are represented. The layer a holder conflicts with is in the rule (`judgeRun` asks per layer) but not in the verdict record, so a held line's named layer, its file list and its rendered text are not modeled, and neither are the titles and summaries that name a predecessor.
- `MergeOrder` / `IssueMergeCompletion`: the relation between two issues, whether it was read, and whether an issue's merge work has completed or could not be read are represented. The sequence numbers, the separate apply-order relation, the peer repositories' snapshots (`Snapshot.Peers`) and the rules observation that decides whether an order may be written and enforced (`RulesObservation`, `CoverageOf`, the `coverage_lost` notice) are gaps, named under "Explicit merge order".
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

### Findings reported to the merge window's design, and their controls

Two behaviors of the rule before the window's spec version 19, both found by this model and reported as findings with their traces (the findings report). The model added no rule to make a check pass (R9, and the model's spec, anti-goals): both were answered by the window's native-stack inheritance decision, which R7 version 19 states and this model now follows ("Stacks"). Each finding stays as a control that restores the rule before the decision at the evaluator's call and must reproduce the saved failure (the model's spec, stacks; the model's verification plan, `c-stacks`).

1. **The lower layer's own rank.** A layer's own merge lands only itself and the layers below it, so the rule before the decision judged it at its own run's rank, while the layers above it were judged at the run's. In the approved case of the run-rank decision — a ready top layer at P0, a ready lower layer at P1 board `U`, and a ready pull request at P1 board `B` that conflicts with the lower layer both ways — the top layer is Free, as the decision requires, the middle pull request is Held by the top layer, and **the lower layer is Held by the middle one**. GitHub merges a layer only when every layer below it passes its required checks, so the run cannot enter while the lower layer is held, and the middle pull request waits for a run that cannot merge. `topReachesQueue` is violated: TLC gives a three-state counterexample on the `stack-rank` fixture (init, one evaluator pass, then stuttering with every fair action disabled). The window's own check must be required for this to bite, which the window's task T7 does; before T7 GitHub ignores it. **Decided:** the lower layer takes the upper layer's rank. **Control:** `no-inheritance` (`noInheritance`), whose saved state `stackLowerLayerBlocksTheRunTest` pins with every fair action disabled, and whose TLC run on the `stack-rank` fixture must violate `topReachesQueue` again. `nativeStackLowerAloneTakesTheUpperRankTest` and `nativeStackFullRunEntersTest` are the decided rule on the same state.
2. **A shared head that a layer joins.** A head that a stack layer shares with another pull request carries one check run, and R6 gives every pull request at it the top ready one's verdict. When that verdict names a holder that is in the layer's own stack, the layer's line says it waits for a pull request that its own merge lands. `judge` excludes a Q in the subject's stack, so the rule named such a holder only through another pull request at the head. `sharedHeadLayerTest` pins the case: 3 and 4 share a head, 4 is ready and held by 2, and 3 is the layer under 2, so 3's line names 2. GitHub then merges neither: 2's merge lands 3, whose head's check fails, and 4 waits for 2. **Decided:** a pull request at a layer's head imports no holder from that layer's stack, and `stackNeverHoldsItself` now states it for every pull request at the head. **Control:** `same-stack-alias` (`sameStackAlias`), under which `sharedHeadLayerTest` names 2 again, `sharedHeadLayerOldRuleDeadlocksTest` pins the state with request 1 closed and every fair action disabled, and TLC on the `shared-layer` fixture must violate `stackNeverHoldsItself` (the manifest's check) and `topReachesQueue`. `sharedHeadLayerNamesNoStackHolderTest` and `sharedHeadLayerStackEntersTest` are the decided rule on the same states.

Both had one root: a layer's verdict was read apart from the run that will land it, while GitHub reads every layer's check before it merges that run.

The shared-head deadlock used to violate the conflict-release and top-entry properties even when the evaluator ran. `sharedHeadTopEntersTest` replays the case under the current rule. `sharedHeadOldRuleDeadlocksTest` and the planted fault `shared-head-per-member` keep the old outcome visible.

A dismissed approval can be restored before the evaluator posts. If the holder then waits for an unfinished issue, it neither enters nor merges, so there need not be a new verdict that removes the hold. `restoredApprovalBeforeEvaluationKeepsConflictHoldTest` observes the hold on current facts. `sustainedApprovalLossReleasesConflictHoldTest` observes the opposite case, where approval does not return.

## Interface to a larger system model

Consumed observations are issue identity and resolved rank, pull-request identity and head, approval/check facts at heads, conflict answers at a base, and queue events. An approval can be at an older head; head-scoped facts can be unread; a GitHub event can be delayed, or lost until the reconcile reads GitHub. Rank and issue links are Dispatch's own records. Environment actions may occur in any enabled order. Cached input snapshots and overlapping/reordered posting passes are outside this atomic evaluator boundary.

Emitted observations are one posted verdict per head, with each member's number, kind, holders and unread reasons. The merger can enter a request on a passing **posted** verdict before it is recomputed. The window emits no removal. GitHub emits group creation, group results, and queue exits with causes. Under weak fairness, lag is finite but unbounded in steps; without it, the model permits indefinite lag.

The shared identities with a workflow model are the issue key, pull-request number, and pull-request head. A system projection keeps `state.facts.prs[n].rank.issueKey`, `state.facts.prs[n].head`, queue membership, `state.recorded` and `state.posted[head]` including its member-number map and observed facts. It must not replace the head-keyed map with one verdict per request, discard unread-vs-absent, merge Dispatch's records into the inputs, or reinterpret a stale pass as a current judgment. `entered`, `wasHeld`, `freed`, `landed`, and the sticky safety flags are test observations, not emitted production fields. The enclosing system model is not defined here.

## How the pipeline runs this model

The manifest entry at the end of this document follows the pipeline's format at `57531feb7001` (`tests/models/README.md` there), the head of cybermonklabs/legion#6529, where the pipeline's command is Python. The pipeline's Go command is to keep that head's behavior and tests (the models pipeline's plan, decision 23); no result in this document comes from it. Run the model with the command that `tests/models/README.md` names under "Commands"; this document does not repeat it.

- `quint.main` is `merge_window_checks.qnt`, module `merge_window_checks`: TLC's twelve fixtures, the four stack ones and the three explicit-order ones among them. The exhaustive stage runs there at both depths: the non-temporal `hold` invariants together in one TLC run, each again alone after a combined violation, and each temporal property, `violate` property, witness and fault in a run of its own.
- The simulate stage overrides the module to `merge_window_full`: the full model with a transition counter, which reaches stacks through the restack event and an explicit order through the order and completion events. It checks the non-temporal `hold` invariants together in one run, each non-temporal `violate` property in a run of its own, and every witness in one run. Its seed is 6540 at `ci`; at `deep` each simulator run draws a new seed and names it in its result. Its module is not the exhaustive stage's, so TLC runs each `violate` property, witness and fault also where the simulator decided it.
- A fault counts only when it refutes its named property, after that property's sound run succeeds.
- The four Go properties run in the `go-tests` stage on the window's package. All four need the pinned Quint, and `TestWindowSequenceAgreesWithTheModel` and `TestCapturedTraceIsAcceptedByTheModel` also need a PostgreSQL server that `DISPATCH_TEST_DATABASE_URL` names (`requireDatabase` in `model_sequence_test.go`). Without either, they fail and do not skip. The format at `57531feb7001` has no field that says a Go test needs PostgreSQL.
- The entry has 36 properties, 32 of Quint and 4 of Go, and fifteen faults. At `deep` it needs 37 TLC runs: the combined hold run, 11 temporal properties, 2 non-temporal `violate` properties, 8 witnesses and 15 faults. Its deep bound is **600 seconds per TLC run**, unchanged from the approved bound, so the runs need 22,200 seconds. The validator holds each model's deep runs to one 350-minute job, 21,000 seconds, so it refuses this entry at `depths.deep`, and while it does, no `run` starts, since `run` validates the whole manifest first. The entry keeps the bound: the pipeline owner must schedule that work without shortening a bound, dropping a property or claiming a timed-out check passed; this model change does not alter CI scheduling.
- `depths.ci.limit` is 5 minutes, the most the validator takes, and `run` at `57531feb7001` does not enforce it. The measured `ci` runs of this model take far longer ("The pipeline" and "The stack step", below), so the limit is not met, and a CI leg that ends the runs at the limit fails.
- `merge_window_deep` is not in the manifest: no run of its exhaustive check has finished (below). Its runs, the inductive invariants and the bounded-environment runs are build Jobs outside the pipeline, recorded below.

## What each kind of run proves

| Kind of run | Instance | What it proves | What it leaves open |
| --- | --- | --- | --- |
| Simulator, the pipeline's `simulate` stage | Full model: requests 1 to 4, heads 1 to 8, every R5 action and the restack | Each non-temporal property on 10,000 sampled behaviors of at most 30 transitions (`ci`); each of the faults that name a state property that the samples reach is caught | States the samples miss; no temporal property |
| TLC, the pipeline's exhaustive stage | `merge_window_checks`: twelve fixed starts on four requests, one environment action each | Every property, the temporal ones under their fairness, in every reachable state of those twelve slices | The other environment actions; at the stack step the temporal hold properties gave no result within the `ci` bound (below) |
| TLC, `merge_window_deep` | Requests 1, 2 and 4, every R5 action | Each violation, observation and fault counterexample it finds is a real behavior of the full environment | The hold properties: the one run of them was stopped at 30 minutes with no result (below) |
| Apalache, inductive invariant of `merge_window_deep` | Requests 1, 2 and 4, every R5 action, every state of the types, at any distance from the start | That the start state meets the invariant, and that every state of the types meeting it meets the six safety properties. So the decided rule's verdicts for any facts of the types meet the four holder properties against those facts | That a step keeps the invariant: no result (below). So no claim about reachable states follows yet |
| TLC, `merge_window_deep` with `stepWithin(K)` | Requests 1, 2 and 4, every R5 action available, at most K environment events per behavior | At K = 1, the four temporal properties under their fairness in every reachable state, one combined run | Behaviors with more than one environment event; K = 2 was still growing when stopped at 60 minutes |
| TLC, `race_bounds` | Full model, every behavior of at most 1, 2 or 3 transitions | The race's length (none in one transition, one in two) and the six safety properties to depth 3 | Deeper behaviors |

The stack step keeps every earlier result for behaviors with no stack: a pull request outside a stack has a landing run of one layer, lends and inherits no rank, and imports no holder from a stack, where `judgeWith` is the rule as it stood, and the model's earlier numbers were measured on that rule. The explicit-order step keeps every earlier result the same way: with the order relations read and empty, `orderBlind` is false, no check carries an order part and the effective ranks are the native ones, so each behavior without an order is the one the stack step checked. The numbers below are measured again where the state space changed.

**The remaining gap, in plain words.** No run so far shows that the six safety properties hold in every reachable state of the full environment. TLC has not listed those states: in a 30-minute run it found 189 million and was still at depth 9. Apalache proved that the start meets the inductive invariant and that the invariant gives the six properties, but has not yet shown that a step keeps the invariant; until it does, the safety properties of the full environment rest on the simulator's samples, the depth-3 run of `race_bounds` and the fixtures. The temporal properties are checked in the full environment only with at most one environment event per behavior. All six planted faults are caught by the pipeline's fixtures at both depths and by TLC in the deep module; `shared-head-per-member` only with at most three environment events, since its run with every R5 action at its bound gave no result. With stacks, the fixtures' temporal hold properties gave no result within the `ci` bound at the stack step, so neither they, nor `topReachesQueue` under native stack rank, nor the temporal faults have an exhaustive result on all twelve fixtures yet; `stackInit` checks the four stack fixtures alone ("Native stack checks", below). The explicit-order step adds three fixtures, three `hold` state properties, one temporal hold with its control, two witnesses and four planted faults, and no checker has run on it: `orderInit` checks the three order fixtures alone ("Explicit order checks", below), and the inductive invariants were measured before this step, so neither covers the order rule yet. None of this changes a property: each is the one the spec states, and what is missing is proof work, listed under "Apalache, the inductive invariant".

## Commands and measured results

Every result named below as an earlier one was measured on 2026-11-29 at the commits it names, in cybermonklabs/legion: the model at `de319dc8217` (its later commits change only `merge_window_deep.qnt`), the bounded steps at `1e7b3703c13` and `f8384033573`, the inductive invariants at the commits their table names, and the models pipeline's branch at `c159825d070`, the commit with the per-depth TLC time bound, or at `0c9f935f55d` where a row says so. TLC, the pipeline and the longer Apalache checks ran in Kubernetes build Jobs with `runs/`; the shorter Apalache checks ran on the development box, one solver thread each. Seconds are wall-clock seconds of the whole check. "The stack step" below holds the results measured on this change; the earlier results stand for the rule they do not change, and each run whose state space the stack step widened is named there.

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

### The stack step

The models pipeline's branch at `7abbde2b7ad0`, with this directory at `7e9b593d26a0` (its `.qnt` files are byte for byte those of `600a82b9cda8`) and its manifest entry, ran `python3 tests/models/models.py run merge-window --depth ci` on the development box from 2026-11-30T04:10:24Z to 06:17:38Z (TLC with 4 workers, 4 GiB and the default 1,800-second bound per check); it exited 1:

- Every hold safety property passed in `simulate` and in `exhaustive`, each of the seven faults that name one was caught in both, and every violate property and witness gave its trace.
- `topReachesQueue` failed: a four-state counterexample on the `stack-rank` fixture (6,908 distinct states, depth 7, 64 s), finding 1.
- `staleBecomesCurrent`, `holderEventuallyReleased` and `readyReachesQueue` gave no result within 1,800 seconds. Their last progress lines counted 473,396 distinct states with 31,684 left on the queue (depth 18), 495,430 with 15,654 left (depth 20), and 211,941 with 57,026 left (depth 14, four tableau branches). Before the stack step the fixtures had 243,212 distinct states; the stack step's combined hold check, with 8 workers and 16 GiB, counted 510,119 (383 s), measured before its last restatement of `holdersConflict` and `stackNeverHoldsItself`.
- So `own-push-only` and `shared-head-per-member`, which name temporal properties, were not run: the pipeline runs a fault only after its property passes unpatched.

### Native stack checks

No checker has run on the native stack step yet; record each result here with its revision. From this directory, with the pinned tools:

```sh
quint typecheck merge_window.qnt   # and merge_window_checks.qnt, merge_window_test.qnt, merge_window_deep.qnt, race_bounds.qnt, temporal_scenarios.qnt
quint test merge_window_test.qnt --seed=6540      # 74 cases
quint test merge_window_test.qnt --seed=6540 --match='nativeStack|sharedHeadLayer|stackLowerLayerBlocksTheRun|stackRunRank'
```

The four stack fixtures alone (`runs/checks/stack-native.txt` holds each line for `runs/run-checks.sh`):

```sh
quint verify merge_window_checks.qnt --main merge_window_checks --init=stackInit --backend=tlc \
  --invariants entryRespectsCurrent holdersReady holdersHigher holdersConflict highestNeverHeld windowNeverDequeues stackNeverHoldsItself noRaceInOneTransition
quint verify merge_window_checks.qnt --main merge_window_checks --init=stackInit --backend=tlc --temporal=topReachesQueue
```

With `faults/no-inheritance.patch` applied in a scratch copy, the second command must report `topReachesQueue` violated on `stack-rank`; with `faults/same-stack-alias.patch`, `--invariant=stackNeverHoldsItself` and `--temporal=topReachesQueue` must each be violated on `shared-layer`. A result on these fixtures is not the proof: the pipeline's runs on all twelve fixtures, the simulator on the full model and the deep module's runs stay the obligations.

### Explicit order checks

No complete safety or temporal result is recorded for this revision. The deterministic suite declares 74 cases; run it in full and retain the named controls. The focused order run below includes the impossible-order, queued-stay and rank-uncertainty regressions; it does not establish a universal invariant or liveness claim:

```sh
quint test merge_window_test.qnt --seed=6540 --match='[Oo]rder'
```

The three order fixtures alone (`runs/checks/order.txt` holds each line for `runs/run-checks.sh`):

```sh
quint verify merge_window_checks.qnt --main merge_window_checks --init=orderInit --backend=tlc \
  --invariants entryRespectsCurrent holdersReady holdersHigher holdersConflict highestNeverHeld windowNeverDequeues stackNeverHoldsItself orderEntrySafe orderConflictAcyclic queuedWorkPreserved noRaceInOneTransition
quint verify merge_window_checks.qnt --main merge_window_checks --init=orderInit --backend=tlc \
  --temporal=orderHolderEventuallyReleased,topReachesQueue,readyReachesQueue,staleBecomesCurrent
quint verify merge_window_checks.qnt --main merge_window_checks --init=orderInit --backend=tlc --invariant=someOrderHeld
quint verify merge_window_checks.qnt --main merge_window_checks --init=orderInit --backend=tlc --invariant=someOrderReleased
```

Each witness run must report its invariant violated: that violation is the trace in which a check holds an entry for an unfinished predecessor, and in which a check frees a member after its predecessor completed. The control `--temporal=orderHolderWithoutEvaluator` must be violated, since without the evaluator no later verdict drops the holder. In a scratch copy, `faults/no-order-hold.patch` must violate `orderEntrySafe` on `order-cycle`, `faults/no-order-inheritance.patch` `orderConflictAcyclic` on the same fixture, `faults/order-after-entry.patch` `queuedWorkPreserved` on `order-queued`, and `faults/no-order-release.patch` `orderHolderEventuallyReleased` on `order-cycle` or `order-chain`. A result on these three fixtures is not the proof: the pipeline's runs on all twelve fixtures, the simulator on the full model and the deep module's runs stay the obligations, and so does a saved race trace written again for this step's state record ("Files and tools").

### Definition controls

The following controls were measured at `bce832156ee`, when the module had 23 cases. Those historical results are not results for this revision. Each applied one patch to a private copy of `merge_window.qnt` and ran `quint test merge_window_test.qnt --seed=6540 --match=TEST`; each made its test fail, and the unchanged module passed its cases then.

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

The directed race source is `lostEnqueueStep`: request 1 enters with `delivered=false`, then request 2 with `delivered=true`, with no evaluation between them. Its successful full queue read happens after admission, so it cannot erase the admitted race. `acceptedRaceQueueReadTest` asserts the lost first membership, the stale passing post and currently failing truth before request 2 enters; after entry it requires `raceEntry=true`, both safety flags false, all recorded membership equal to facts, and the one loss retained. A later evaluation must not clear the race flag.

```sh
quint run merge_window_checks.qnt --main=merge_window_full --step=lostEnqueueStep \
  --backend=rust --n-threads=1 --seed=6540 --max-samples=1 --max-steps=2 --mbt \
  --invariant=noRace --out-itf=traces/accepted-race.itf.json
```

At source revision `7483aa9047fd0c98a4a30781bf4645ec07ca36a5`, the parent ran the directed command and obtained the intended `noRace` violation (exit 1, 211 ms), not a checker error. The generated fixture has three states: `init`, then `lostEnqueueStep(n=1, delivered=false)`, then `lostEnqueueStep(n=2, delivered=true)`. Its final state has `raceEntry=true`, `badEntry=false` and `badOrderEntry=false`. The canonical file's SHA-256 is `b46c86caa7b1d10a70bc4d448348d5d2f4da2c14fc299bb0468d60e394d7248d`. The historical trace remains separately preserved. Both generated transitions use the directed wrapper's label; replay must read their exact choices rather than treating the label change as another action or relaxing state comparisons. This one observed race does not establish a universal property or complete the implementation replay.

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

Each patch in `faults/` is a repository-root `-p1` diff: run `git apply -p1 tests/models/merge-window/faults/NAME.patch` in a scratch copy of the repository. All fifteen change only the `evaluate` call of `merge_window.qnt`, which every module runs: each sets one field of the `Faults` record that the sound call passes as `SOUND`. Do not patch a property definition. The rows for the first six were measured before the stack step, on the rule they do not change; the three stack faults were measured at the stack step ("The stack step" above), before the native stack step, which `per-layer-rank` restores together with the rule before the run-rank decision, since that rule had no inheritance. No fault has been run on the native stack step or on the explicit-order step yet. Each hunk of the fifteen names line 708; in this revision its first line, the comment above the call, is line 709, so `git apply` applies it one line lower.

| Patch | Named property | The pipeline at `ci` | TLC, `merge_window_deep` (30 workers) |
| --- | --- | --- | --- |
| `own-push-only.patch` | `staleBecomesCurrent` | Caught in `exhaustive` (fixtures) | Caught: temporal counterexample, 2,681,317 states, 321 s |
| `approval-only.patch` | `holdersReady` | Caught in `simulate`; caught in TLC by the build Job's command | Caught, 82,607 states, 9 s |
| `window-dequeues.patch` | `windowNeverDequeues` | Caught in `simulate`; caught in TLC by the build Job's command | Caught, 209,559 states, 12 s |
| `unread-as-none.patch` | `entryRespectsCurrent` | Caught in `simulate`; caught in TLC by the build Job's command | Caught, 2,037,536 states, 29 s |
| `ignore-conflicts.patch` | `holdersConflict` | Caught in `simulate`; caught in TLC by the build Job's command | Caught, 18,672 states, 9 s |
| `shared-head-per-member.patch` | `topReachesQueue` | Caught in `exhaustive` (fixtures) | With `stepWithin3` (at most 3 environment events, at `4da46b98f0b`): caught, temporal counterexample of 6 states and a stutter, 19,439,394 states, 4,006 s. With every R5 action at its bound: no result at the 3,600-s bound (21.2 million states); with `stepWithin4`: no result at the 7,200-s bound (37,380,376 states, still at depth 7) |
| `top-layer-only.patch` | `entryRespectsCurrent` | Caught in `simulate` (4 s, measured here) | Not run |
| `no-stacks.patch` | `stackNeverHoldsItself` | Caught in `simulate` (4 s, measured here) | Not run |
| `per-layer-rank.patch` | `holdersHigher` | Caught in `simulate` (4 s, measured here) | Not run |
| `no-inheritance.patch` | `topReachesQueue` | Not run on this revision; it must give the saved counterexample of finding 1 on `stack-rank` | Not run |
| `same-stack-alias.patch` | `stackNeverHoldsItself` | Not run on this revision; it must give the saved state of finding 2 on `shared-layer`, and `topReachesQueue` is violated there too | Not run |
| `no-order-hold.patch` | `orderEntrySafe` | Not run on this revision; the check must let a dependent enter while its predecessor has not merged, on `order-cycle` | Not run |
| `no-order-inheritance.patch` | `orderConflictAcyclic` | Not run on this revision; the three requests of the decision must wait in a ring, on `order-cycle` | Not run |
| `order-after-entry.patch` | `queuedWorkPreserved` | Not run on this revision; the queued request must be held for an order added after it entered, on `order-queued` | Not run |
| `no-order-release.patch` | `orderHolderEventuallyReleased` | Not run on this revision; the hold must stay after the predecessor's merge completed, on `order-cycle` or `order-chain` | Not run |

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
| `no-order-hold.patch` | `entryRespectsCurrent` (not measured) | The sound rule holds the entry the faulty one lets through, so the entry's sticky comparison with the sound verdict also fails | Not measured |
| `no-order-inheritance.patch` | `holdersHigher` (not measured) | A holder named without the inherited rank does not outrank the member it holds by the effective ranks the property reads | Not measured |
| `no-order-release.patch` | `topReachesQueue` (not measured) | A hold that never lifts keeps the top ready request, whose order the facts have met, out of the queue for ever | Not measured |

`holdersHigher` first required a holder to outrank every top request at a head. With two tied top requests that are each held by a different holder, that form fails without any fault, and the ignore-conflicts sweep found such a state (13.550 s). The property now asks that a holder outrank one of the top requests (each top request is held, each by a holder above it), and the same run then holds (32.983 s). The simulator's "no violation" rows are sampled evidence, not a proof that a fault has no other effect in the full model.

## Manifest entry

This is the candidate entry for `tests/models/manifest.json` in the Go pipeline format.
The published entry also needs `owner`, the issue key.
Keep the entry with its owner outside the repository until the pipeline and its publication rules are in place.
`runs/run-pipeline.sh` runs the earlier Python pipeline against an earlier manifest entry.
That pipeline does not accept the `postgres` field.

- `code` names the window's package, `packages/envoy/internal/dispatch/mergewindow`, so a change to it selects this model.
- `go_tests` names the four Go tests of that package, one for each Go property. Only the sequence and captured-trace replays request PostgreSQL.
- `depths.deep.simulate` names no seed: at `deep` each simulator run draws a new one.
- With its owner, `validate` refuses the entry at `depths.deep` alone ("How the pipeline runs this model").

```json
{
  "id": "merge-window",
  "kind": "quint",
  "protocol": "This model covers the merge window of Dispatch: the verdict its evaluator posts at each pull request head from delivery rank, readiness, conflict answers, native stacks and explicit merge order, the reconcile that repairs lost GitHub events, and entry to and landing from GitHub's merge queue.",
  "dir": "tests/models/merge-window",
  "code": ["packages/envoy/internal/dispatch/mergewindow"],
  "quint": {"main": "merge_window_checks.qnt", "module": "merge_window_checks", "tests": ["merge_window_test.qnt"]},
  "properties": [
    {"name": "entryRespectsCurrent", "kind": "hold"},
    {"name": "holdersReady", "kind": "hold"},
    {"name": "holdersHigher", "kind": "hold"},
    {"name": "holdersConflict", "kind": "hold"},
    {"name": "highestNeverHeld", "kind": "hold"},
    {"name": "windowNeverDequeues", "kind": "hold"},
    {"name": "stackNeverHoldsItself", "kind": "hold"},
    {"name": "orderEntrySafe", "kind": "hold"},
    {"name": "orderConflictAcyclic", "kind": "hold"},
    {"name": "queuedWorkPreserved", "kind": "hold"},
    {"name": "staleBecomesCurrent", "kind": "hold", "temporal": true},
    {"name": "holderEventuallyReleased", "kind": "hold", "temporal": true},
    {"name": "readyReachesQueue", "kind": "hold", "temporal": true},
    {"name": "topReachesQueue", "kind": "hold", "temporal": true},
    {"name": "orderHolderEventuallyReleased", "kind": "hold", "temporal": true},
    {"name": "staleWithoutEvaluator", "kind": "violate", "temporal": true},
    {"name": "staleWithoutReconcile", "kind": "violate", "temporal": true},
    {"name": "holderWithoutEvaluator", "kind": "violate", "temporal": true},
    {"name": "readyWithoutMerger", "kind": "violate", "temporal": true},
    {"name": "topWithoutMerger", "kind": "violate", "temporal": true},
    {"name": "orderHolderWithoutEvaluator", "kind": "violate", "temporal": true},
    {"name": "noRace", "kind": "violate"},
    {"name": "noRaceInOneTransition", "kind": "hold"},
    {"name": "noRaceInTwoTransitions", "kind": "violate"},
    {"name": "someEntered", "kind": "witness"},
    {"name": "someHeld", "kind": "witness"},
    {"name": "someFreed", "kind": "witness"},
    {"name": "someLanded", "kind": "witness"},
    {"name": "someStackLanded", "kind": "witness"},
    {"name": "someStackHeld", "kind": "witness"},
    {"name": "someOrderHeld", "kind": "witness"},
    {"name": "someOrderReleased", "kind": "witness"},
    {"name": "verdictAgreesWithTheModel", "kind": "hold", "go_test": "verdict-replay"},
    {"name": "windowSequenceAgreesWithTheModel", "kind": "hold", "go_test": "sequence-replay"},
    {"name": "capturedTraceIsAcceptedByTheModel", "kind": "hold", "go_test": "captured-trace"},
    {"name": "conflictOnlySampleTakesEveryNonOrderEvent", "kind": "hold", "go_test": "sampler-coverage"}
  ],
  "go_tests": [
    {"name": "verdict-replay", "module": "packages/envoy", "package": "./internal/dispatch/mergewindow", "run": "^TestVerdictAgreesWithTheModel$"},
    {"name": "sequence-replay", "module": "packages/envoy", "package": "./internal/dispatch/mergewindow", "run": "^TestWindowSequenceAgreesWithTheModel$", "postgres": true},
    {"name": "captured-trace", "module": "packages/envoy", "package": "./internal/dispatch/mergewindow", "run": "^TestCapturedTraceIsAcceptedByTheModel$", "postgres": true},
    {"name": "sampler-coverage", "module": "packages/envoy", "package": "./internal/dispatch/mergewindow", "run": "^TestConflictOnlySampleTakesEveryNonOrderEvent$"}
  ],
  "faults": [
    {"name": "own-push-only", "patch": "tests/models/merge-window/faults/own-push-only.patch", "violates": "staleBecomesCurrent"},
    {"name": "approval-only", "patch": "tests/models/merge-window/faults/approval-only.patch", "violates": "holdersReady"},
    {"name": "window-dequeues", "patch": "tests/models/merge-window/faults/window-dequeues.patch", "violates": "windowNeverDequeues"},
    {"name": "unread-as-none", "patch": "tests/models/merge-window/faults/unread-as-none.patch", "violates": "entryRespectsCurrent"},
    {"name": "ignore-conflicts", "patch": "tests/models/merge-window/faults/ignore-conflicts.patch", "violates": "holdersConflict"},
    {"name": "shared-head-per-member", "patch": "tests/models/merge-window/faults/shared-head-per-member.patch", "violates": "topReachesQueue"},
    {"name": "top-layer-only", "patch": "tests/models/merge-window/faults/top-layer-only.patch", "violates": "entryRespectsCurrent"},
    {"name": "no-stacks", "patch": "tests/models/merge-window/faults/no-stacks.patch", "violates": "stackNeverHoldsItself"},
    {"name": "per-layer-rank", "patch": "tests/models/merge-window/faults/per-layer-rank.patch", "violates": "holdersHigher"},
    {"name": "no-inheritance", "patch": "tests/models/merge-window/faults/no-inheritance.patch", "violates": "topReachesQueue"},
    {"name": "same-stack-alias", "patch": "tests/models/merge-window/faults/same-stack-alias.patch", "violates": "stackNeverHoldsItself"},
    {"name": "no-order-hold", "patch": "tests/models/merge-window/faults/no-order-hold.patch", "violates": "orderEntrySafe"},
    {"name": "no-order-inheritance", "patch": "tests/models/merge-window/faults/no-order-inheritance.patch", "violates": "orderConflictAcyclic"},
    {"name": "order-after-entry", "patch": "tests/models/merge-window/faults/order-after-entry.patch", "violates": "queuedWorkPreserved"},
    {"name": "no-order-release", "patch": "tests/models/merge-window/faults/no-order-release.patch", "violates": "orderHolderEventuallyReleased"}
  ],
  "depths": {
    "ci": {
      "limit": "5m",
      "simulate": {"seed": "6540", "samples": 10000, "steps": 30, "main": "merge_window_checks.qnt", "module": "merge_window_full"},
      "exhaustive": {"workers": 4, "heap": "4G"}
    },
    "deep": {
      "simulate": {"samples": 50000, "steps": 30, "main": "merge_window_checks.qnt", "module": "merge_window_full"},
      "exhaustive": {"workers": 8, "heap": "8G", "timeout": "600s"}
    }
  },
  "inputs": []
}
```
