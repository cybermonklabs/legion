# CI evidence fold

[`ci_fold.qnt`](ci_fold.qnt) models Envoy's fold of one head's CI evidence: source observations, read answers, imported pull-request displays, revisions, per-PR projections and settlements.
The production paths are `packages/envoy/internal/cistore`; source ordering follows `packages/envoy/cievidence`.
`compareRun` and `settledByRead` follow `cievidence.CompareRun`, and `namedRun` follows `cievidence.NewestRunOfName`.

## Concrete and finite entries

`ci_fold.qnt` has one protocol definition, `ci_fold_core`, parameterized by `NORMALIZE`.
`ci_fold` instantiates it with `false` for scripted tests, simulation and concrete replay.
`ci_fold_finite` instantiates it with `true` for exhaustive TLC at both manifest depths.
Both entries declare local `init`, `step`, five hold properties and five witnesses because manifest validation reads declarations in the selected module.
The original 51 `...Test` schedules and their shared run prefix remain once in `ci_fold`; focused diagnostic and claim-order scripts supplement them without replacing a replay schedule.
The core retains `QUEUED_1`, `QUEUED_2`, `completed` and the three `...Of` scripted helpers; they declare no variables and are unreachable from the finite entry's protocol or properties.

For each PR, finite states jointly rename the three live generations: current `C = settlements[p].generation`, published `P = settlements[p].published.generation` and legacy `L = legacySettlements[p].generation`.
Zero stays zero; distinct positive values receive their ascending ranks, so `(27,21,27)` becomes `(2,1,2)`.
`generationRank` keeps `g == 0` at 0 and otherwise sums `(if (C > 0 and C <= g) 1 else 0) + (if (P > 0 and P <= g and P != C) 1 else 0) + (if (L > 0 and L <= g and L != C and L != P) 1 else 0)` over the original unranked tuple.
This equals the number of distinct positive names in `(C,P,L)` at or below `g` for every integer `g`, including zero, negative values, duplicates and unordered tuples.
Every normalized successor, I1, `K == P`, the time class and the guards are therefore unchanged.
The maps are never normalized independently.
Initialization is already canonical.
`rearmProjections` retains its raw `C + 1` rule without clearing claims; native and legacy reclaim also advance `C`, as the writer table below records.
Its class-only branch (`classRearms`) adds no second increment to a write that `rearms` already advances.
Only `commit`, non-committing `observe`, `legacyWrite`, `legacyObserve` and the outer `summary` normalize their complete successor tuples.
The summary visits PR 1 then PR 2 before normalization.
There is no cap, saturation, modulo, disabled successor or smaller input domain.
Alternating legacy success/failure writes remain possible indefinitely.

Current generation starts at zero, only increases, and is the source of publication copies, so it is structurally the greatest live name.
Its raw successor is therefore fresh and greater than every retained name.
Joint ranking preserves every within-PR equality, order and zero test, including an invalid tuple with a published name ahead of current.
There are at most three positive stored names (ranks 1..3); a raw reclaim followed by a rearming bridge can temporarily reach 5 before outer normalization.
Dropping an unused name may lower a rank; it is not a concrete generation decrease or a publication identity.
No model observer compares generations across PRs or accepts an arbitrary historical generation.
Normalizing after each raw update relates the two interpretations in both directions, preserving protocol-labelled transitions, counterexamples, witnesses and action depths.
Concrete scripts keep their literal generation assertions, including 1..6 and exact `g+1`/`g+2`; replay must never use finite ranks.
`timeClass` is not a generation name: normalization leaves every projection's class unchanged and still ranks only `(C,P,L)` jointly, renaming a present `claim.gen` with the same ranking.
The class-only rule moves only `C`, by one raw step and never twice in one write, so `C` stays the greatest live name and I1 and K=P below still hold.
The stored concluded value, the series' kept carried-conflict entries, its bridged set, S1 and each run's read boundary are not generation names either: normalization leaves them unchanged and still ranks only `(C,P,L)`.
A concluded change moves only `C`, by the same one raw step of `rearmProjections`; the other four change only which guards and carried conflicts the evidence takes, whose projections re-arm through that same step, so I1 and K=P still hold.

### Claims and the inductive generation argument

`Settlement` stores `claim = {present, gen}`, not a `marked` bit.
Write `K = claim.gen` while the claim is present; an absent claim has `gen = 0`.
Both loops use the same predicate:

```text
settled(s, l) =
  !s.claim.present &&
  ((s.published.entry.id > 0 && P == C) || legacySettled(s, l))
```

This represents Go's one `SettledEmitted` flag even when a restore-only write changes a legacy record to a derived one.
A claim may outlive a re-arm, so claim presence does not imply `K == C`.

For the following induction only, let `claim.snap` mean the snapshot taken at claim creation.
It is a mathematical history value, not a model variable or a saved projection.
Let `H(o) = (o.id, o.status, o.conclusion, o.other.id, o.other.status, o.other.conclusion, o.concluded.id, o.concluded.conclusion)`.
`H` is time-free: it holds no `timeClass`, as Go's snapshot hash holds no `ObservedAt`; it holds the concluded run's id and conclusion, as that hash does.
The two simultaneous inductive facts are:

- **I1:** `claim.present && K == C ==> !o.legacy && claim.snap == H(o)`.
- **K=P:** `claim.present ==> K == P`.

Neither argument assumes `neverBackward`, `settlementGroupsSafe` or any other hold.
They follow from the writers below, also when an emitted entry violates a safety property.
I1 applies to the repaired restore rules; the restoration mutants can intentionally break it.
K=P depends on the action graph's fused claim/publication, not on safe groups.

| Transition or writer | I1 preservation | K=P and generation effect | Outer normalization |
| --- | --- | --- | --- |
| `init` | No claim. | `C=P=L=0`, absent `K=0`. | Already canonical. |
| `advance`, `changeConclusion`, `rerun`, `secondApp`, `listOnSecondPullRequest` | Change GitHub only, not the claimed PR projection. | Preserve C, P, L and claim. | None. |
| `rearmProjections` | A snapshot-changing derived write advances C, making any current claim old; a change of the stored concluded value is such a write (`concludedRearms`). A legacy-to-derived restore can leave C unchanged only when the incoming claim was already old or absent: I1 excludes a current claim on legacy input. A class-only write under a current claim advances C (`classRearms`), so that claim becomes old; with no current claim it leaves any claim as it was. Non-rearming writes of a derived record preserve H. | Increment C once exactly when `rearms`, `concludedRearms` or `classRearms` holds, never twice; preserve K, P and L, including an old claim. | Raw helper; its caller normalizes. |
| `commit` (`recreate`, committing `observe`, `answerRead`, `answerPartialRead`, `answerUnreadable`) | Named projections use `rearmProjections` and take their derived time class and concluded value; bare answers name no PR, so evidence changes alone do not change a claim's H or a projection's class or concluded value. | P/L/K unchanged; named projections may advance C. | Joint tuple after all named writes. |
| Non-committing `observe` | Uses the same projection/re-arm rule even at unchanged evidence sequence. | P/L/K unchanged; C may advance. | Joint tuple. |
| `legacyWrite` | Its guard requires a primary tuple or time-class change. A tuple change makes `rearms` advance C before setting legacy and dropping other entries and the concluded value. A class-only change advances C where the record is settled or its claim is current (`classRearms`); otherwise no current claim exists and C stays. The build before hashes no concluded value, so dropping it advances nothing. Any retained claim is old. | C+1 for a tuple change; for a class-only change C+1 exactly when settled or the claim is current, else +0; preserve K, P and L. Alternating writes remain unbounded concretely. | Joint tuple. |
| `legacyCarryMasked` | Enabled only on a masked in-progress projection. A current claim was created on completed entries; reaching this mask from it required a rearming H change. Thus any claim is already old before this metadata-only drop of Ext and the concluded value. | Preserve C, K, P, L and the time class. | None. |
| `legacyObserve`, unclaimed | No claim before or after the fused old claim/mark; dropping Ext and the concluded value cannot falsify I1. | Copy C to L; C/P unchanged; K absent; time class kept. | Joint tuple. |
| `legacyObserve`, claimed | Clears the claim before dropping Ext and the concluded value, so I1's antecedent is false. | C+1, clear K; preserve P, L and the time class; no publication. | Joint tuple after reclaim. |
| `summarizePull`, skipped | Not ready or shared `settled` means no write, including no claim clearing. | Preserve C/P/L/K. | Outer `summary` only. |
| `restorePull` before claim or publish | Its write triggers are time-free. Named projection changes follow `rearmProjections`; an H-changing write, or a class-only write, under a current claim therefore makes K<C. A hash-preserving derived bridge keeps I1 true, including a recreated evidence series without a guard. | Preserve P and K; may increment C once by `rearms`, `concludedRearms` or `classRearms`; the written projection takes its derived time class and concluded value. | Outer `summary` only. |
| Current-claim renew | Before the bridge, I1 gives nonlegacy input and the original H. The post-bridge generation/H recheck refuses any change and retains the old claim; a class-only bridge write advances C under the current claim, so the recheck refuses it too. Otherwise the same pass emits the same snapshot. | Emission copies C to P with K=C; marking clears K, crashing retains K=P=C. Refusal moves no P/K. | Outer `summary` only. |
| Old-claim reclaim, then pre-claim bridge | Reclaim clears K; the bridge cannot create another claim because the cached generation CAS is now stale. | C+1 and clear K, then +0 for a restore-only bridge or +1 for `rearms`, `concludedRearms` or `classRearms` (+1/+2 total); preserve P/L and emit nothing. | Once after the whole summary pass. |
| Unclaimed pre-claim bridge and `settle` | Every bridge write defers. Otherwise repaired restoration has supplied a nonlegacy record and unchanged H, so the fused claim+emission creates exactly that snapshot. Marking leaves no claim. | The only newly persistent claim is a crash publication: K=P=C. A normal publication copies C to P and clears K. | Outer `summary` only. |
| `expire`, `startRead`, `publishRevision`, `crashBeforeRevisionMark` | Preserve the PR projection, its time class, its concluded value and the claim, even when evidence expires. | Preserve C/P/L/K. | None. |
| `summary` (`publishSettlements`, `crashBeforeSettlementMark`) | Compose the cases above in PR 1, PR 2 order. Neither PR's generation feeds the other's. | No generation write beyond those cases; a P move never leaves an older claim. | Joint tuple after both raw visits and raw crash guard. |

The table covers all 20 leaves, including initialization, and every internal generation writer.
Projection re-arms move C while leaving K and P unchanged; reclaims move C and clear K without changing P.
P moves only with no older claim; claim creation is fused with publication; and claim clearing is reclaim or `MarkSettled`.
Induction therefore gives K=P whenever a claim is present.
Normalization ranks C/P/L jointly as before, renames `claim.gen` with that same ranking when present, and resets it to zero when absent.
Since K aliases P, no fourth generation name or larger stored-rank domain is needed.
The current-maximum argument also survives both reclaim writers: they only increase C, while P and L only copy C.
A future claim-without-publication action would invalidate the K=P argument and requires a new joint-ranking proof and bound table.

The model stores no `claim.snap`, so it does not compare a stale claim's historical hash.
It reclaims any eligible K<C claim without trying to renew it.
For K=C, I1 justifies using the current projection as the claim's independent snapshot oracle; replay checks Go's `Claim.Hash` against that frozen oracle.
This is not a claim that every Go state satisfies I1.
The separate legacy hash-changing/no-generation-bump/current-claim row of the Go R6 tests is **Go-only**: the modeled `legacyWrite` requires a primary tuple or time-class change, bumps C for a tuple change and moves no time-free hash for a class-only change, `legacyCarryMasked` requires a mask, and claimed `legacyObserve` clears the claim.
None represents that Go-only row, so neither the model's reachability claims nor the three-register proof cover it.
No TLC, Go replay, seed-coverage or timing pass follows from these source-level arguments.

The two diagnostic variables below do not enter protocol guards, properties, source ordering, generation normalization or publication decisions.
In the finite instance every leaf writes `mbtStep = MBT_IDLE`, and every transition writes `settlementEmissions = List()`.
Initialization establishes these constants, so each carrier has one reachable value and adds no state-space multiplier.
All other fields keep the bounds listed below; source/reached/revision series require sequence-increasing commits, and settlement `top` is an entry rank, not a generation counter.
Under the current-maximum invariant, each PR has at most 12 canonical C/P/L shapes and both PRs at most 144 before correlations; this is not a measured total state count.
The primary time class adds at most three values to each PR projection, not a generation name; it and the time-aware admission may increase reachable states, and no timing improvement or 300-second fit follows.

### Concrete replay diagnostics

`mbtStep` has exactly `leaf`, `id`, `p`, `observation` and `read`.
Each of the 19 protocol leaves plus `init` owns one atomic assignment, starting from `MBT_IDLE` and setting only its literal leaf name and real arguments.
`advance` and `changeConclusion` record `id`; `recreate` and `observe` record `observation`; the three answer leaves record the full selected `Read`; `legacyWrite` records `p` and `observation`; `legacyObserve` and `legacyCarryMasked` record `p`.
Every other leaf has no arguments, and unused fields stay neutral.
`change`, `commit`, `summary`, `step` and the three `...Of` helpers never replace the leaf label.
The answer helpers still select a pending read and call its real answer leaf.

`settlementEmissions` records at most two `{pull, published}` values in PR visit order for one transition, including identical unmarked resends.
The single `settle` decision returns both the next settlement and whether that branch emits.
`SummaryResult = {pass: SummaryPass, emissions: List[Emission]}` keeps diagnostics outside the protocol-only `SummaryPass`.
Skipped and restoration-only branches emit nothing.
Initialization and every nonsummary transition clear the list.
`summary(false)` still requires raw `after.pass != before`, before normalization, regardless of emissions or the previous leaf label.
A restoration-only pass can therefore enable a crash without emitting, while an identical unmarked resend cannot enable one merely because its emission list is nonempty.
The two focused diagnostic scripts assert these cases without changing an existing schedule.

The manifest keeps concrete CI simulation at 10000 samples by 20 steps, deep simulation at 200000 by 40, and scripted checking at 10000 samples.
CI exhaustive search uses two TLC workers and its existing heap; deep keeps four workers and its existing heap.
Deep timeouts are hold 1800s, witness 600s, fault 1200s and transpile 300s.
The one combined hold, five witness and five fault searches plus six transpiles total 12600s of timeout bounds, within the existing 21000s validator ceiling.
Concrete simulation and finite TLC use different entries, so a sampled witness cannot replace a finite exhaustive search.
All five Quint faults target the shared core and run at `stage: "exhaustive"`.
This representation is not an exhaustive, five-minute timing or Go replay pass.

## Scope

The head has two check runs of one name and can appear on two pull requests.
Run 2 is either run 1's rerun from the same App (`rerun`) or a second App's run of the same name (`secondApp`, `github.shared`).
Each run advances from queued to in progress to completed success.
One App can change one completed run's conclusion to failure, once.
Thus failure is a later source state than success for the same id in this model, not a general ranking of GitHub conclusions.
A higher check-run id is the newer run of the name.
GitHub retains every observation in `inflight`, so delivery may be late, duplicated or reordered.
GitHub stops changing after the first evidence expiry; earlier observations can still arrive.

### Source state and imported displays

A PR in-progress entry with an empty conclusion is a display, whether legacy or derived, masked or unmarked.
Against a known run, importing it changes no status, conclusion, provenance or hold, commits no evidence version and asks no read.
Against an unknown run, it imports only a held queued lower bound with no invented time.
Its `provenance` is the earliest bridge version and stays there until real source input confirms it.

Genuine sparse completed-with-conclusion and pre-start queued entries remain source facts, ordered by `compareRun` even while held for missing full fields.
Their provenance is 0, as for full observations and read answers.
`sourceNeverAhead` and source-order tracking count those sparse states, not just the last full revision row.
`Run` keeps the working source fields (`status`, `conclusion`, `unresolved`, `read`, `seq`), `provenance`, `held` and a separate `full` row.
While held by a sparse update, `full` retains the whole last full source state; without one it stays `ABSENT`.

`takeRun` takes full webhook observations and read answers.
`importRun` takes genuine sparse facts; `importDisplay` imports only an unknown display lower bound.
For source-established sparse facts, equal webhook metadata clears no hold, changes no full row and commits no evidence version or revision; any owed read stays owed.
An independently required guard transition keeps its existing conditions and effects.
An accepted equal read can supply the full row even when its boundary is below the sparse commit.
For an unconfirmed display lower bound (`provenance > 0`), the first real source observation clears the hold and commits one version; later equal source observations commit none.
A PR-only projection write commits no evidence version.

Source comparison is status first, for reads and observations alike.
Equal source observations change nothing.
Differing completed observations leave the run unresolved and ask a read.
A run that turns unresolved takes one form whatever the arrival order, so two orders of the same writes keep one record (R6): no conclusion, no read, the version of that first transition, and no time in its projection.
It stays held only while every observation of it was a sparse fact (a record's entry or a carried concluded value); a webhook or a read answer, also one that arrives after the transition, makes it full.
Its revision row is the run itself once it is full; while held it keeps the last full row from before its sparse facts, which no arrival order changes, so a carried run never turns `ABSENT`.
Later completions change nothing else.
Every path to it takes this form: differing completions, a differing read below its boundary, a carried concluded conflict and a completed observation of a guarded run.
A completed read settles unresolved or differing state only when its boundary covers the version that took that state.
A completed state taken after the boundary stays unresolved.
Of differing completed read answers, the later read wins.
A stale observation differing from a held read answer makes the run unresolved again.

An unresolved or guarded run displays `in_progress` with no conclusion.
For a shared name, the primary entry does so while either App's newest run is unresolved or guarded.
That primary entry may therefore be masked even though its own id is not marked.
`bridgeProjection` treats every in-progress empty-conclusion entry as a display, including one carried by a legacy metadata write that dropped the marker.
The same rule deliberately loses progress known only from an old writer's genuine in-progress entry until a real source observation or read confirms it.

### Bridge, marker and guards

The bridge reads the latest persisted PR projections, not published settlement snapshots.
It visits PR 1 before PR 2 and each primary check before its `other_runs` entry.
These projections survive evidence expiry.
Each contains the highest-id run of the name and, for a shared name, the other App's newest run.

The per-projection `guarded` flags represent `ext.unresolved_runs`: only projected run ids that evidence held unresolved or guarded, with no saved conclusion.
The series holds each run's guard version (`guard`, zero when no live guard) and whether a read cleared a guard (`covered`).
Each run also keeps the boundary of the read whose time `read` keeps, and the record keeps `first`, the version of the series' first commit (S1).
A live or cleared guard, an unresolved run, or a read answer at a boundary at or above the constraint's version proves the run within the series.

The record keeps `bridged`, the pull requests whose record a committing change of the series bridged or wrote; it goes with the series.
A committing change adds each pull request whose record it bridged.
A committing `recreate` or `observe` also adds the lowest-numbered listed pull request, which the replay writes first: `observe` calls `Record` once for each listed pull request in order, and only the first call commits.
An answer commit names no pull request, and a summary commit names only the claimed one, whose record it bridges, so each adds only what it bridged.
Go records a written key only after that record write commits; the model takes the commit and the record write in one step, with no crash between them, so it adds the key in that step, and the crash and lost-race cases are Go's rows.

The bridge seeds a guard at its current version only if the series has no proof of the run:

- For a run whose id is in the PR record's marker; the constraint's version is S1.
- For every run bridged from a legacy record with no active evidence, completed runs included (Option X); the constraint's version is S1.
- For every run bridged from a legacy record, after the series' first commit, of a pull request not in `bridged` (Option X's second trigger, `o.legacy and (not(active) or not(bridged.contains(p)))`); the constraint's version is the version that bridges it.

A read below the constraint's version began before the record it imports was bridged, so it is no proof of that record.
Seeding a guard commits a version and asks a read.
A stale marker within a series seeds nothing, commits nothing and asks nothing.
Expiry removes guard records and `bridged`, so surviving markers and legacy records re-stamp at the next series' first version.
A pre-expiry read cannot clear that new guard.
Only an answer containing the run with boundary at or above the guard version clears it.
A partial answer containing the run can clear it while the head stays incomplete.
An unreadable answer, an answer omitting the run and a low-boundary answer clear no guard.
A completed webhook observation of a guarded run makes it unresolved, with no conclusion, and asks a read.

### Reads, revisions and publications

The head sequence never restarts, including after expiry.
Every observation-created series is incomplete and asks a whole read, including queued creation.
A whole read answer commits a version and marks the record complete unless a run remains held.
A partial answer commits but leaves the record incomplete.
An unreadable answer commits without taking run state or clearing guards; it renews the read only for input its bridge took or a version newer than its boundary.
Bare answers name no PR and update no PR projection.

A revision contains full source rows, never an unconfirmed display lower bound or a guard record.
A held run without a prior full row is omitted, represented by `ABSENT` in the bounded text map.
If an earlier revision carried a run, a sparse source advance retains its whole last full row in later revisions of the same series while held.
The working source state still advances and governs ordering, projection and settlement.
Each committed version freezes its text in an owed revision.
At most two revisions are owed; a third change waits for a slot.
Publication takes the first owed revision only.
A crash before the mark leaves that exact sequence and text for resend.
`sender.published` retains the last published revision so the invariant also checks source retention after earlier revisions leave the owed queue.

Settlements come from each PR's own persisted projection and wait for every projected run, including the other App's run, to finish.
They do not wait for head completeness.
The name's group is failed if either App's newest projected run failed, while its id remains the primary run's highest id.

Before a claim or publish, the summary pass uses one restore path for legacy and derived records.
With active evidence, `requiresRestore` always restores a legacy record, even when its check tuples already match.
It also restores a derived projection when the primary or other-run ids, statuses or conclusions differ; a time class alone never requires a restore.
An equal legacy-to-derived conversion commits no evidence version and advances no generation unless `rearms` or `classRearms` requires it.
The per-run gate (`gated`) checks completed entries whose own run is unresolved or guarded.
There is no name-wide gate.
The refresh condition is a bridge change, the per-run gate, or a required restore.
A refresh the evidence already accounts for writes only the projection and commits no evidence version.

Each native PR pass first skips a non-ready or shared-settled record, keeping any claim.
A current-generation claim renews and runs `bridgeBeforePublish`; authorization then rechecks H and C.
A hash- and generation-preserving bridge permits same-pass emission; otherwise the pass refuses without emission and retains the claim, at its old generation if C advanced.
An older-generation claim instead reclaims (+1 C, clear claim), then runs `bridgeBeforeClaim`.
The bridge adds only the existing re-arm increment, so that pass advances C by exactly +1 or +2, emits nothing and leaves no claim.
With no claim, any pre-claim bridge write defers, including an equal legacy conversion; with no write, claim and emission are fused.
A successful mark clears the claim; a crash keeps it at C.
A non-ready record is not claimed; it still needs a real named write to refresh it after a bare answer.

### Legacy writes and generations

`legacyWrite(p, o)` models the build before folding a webhook observation into PR `p` (`applyCheckRun`).
A lower id changes nothing; a higher id replaces the primary entry.
For one id, `observationMayReplace` compares `o`'s own time class with the stored class, as frozen main compares times.
A stored entry with no time takes any time; a stored start takes a start or a completion and refuses no time; a stored completion takes only a completion.
At an equal time main's status rank decides, a completion above the other statuses.
A write requires a change of the primary id, status, conclusion or time class.
So a masked in-progress entry with no time takes both an in-progress observation, which supplies its start, and a queued observation with no time.
A write drops the marker, `other_runs` and the concluded value, sets `legacy`, stores `o`'s own time class and represents schema 1.
It never writes evidence.
`legacyObserve(p)` uses the same settled refusal as this build, so it cannot republish a generation either build already marked.
On a completed, unsettled, unclaimed record it publishes the primary-only group on a separate channel and marks at C, dropping Ext with no increment.
On a claimed record it instead reclaims only: C+1, clear claim, drop Ext and leave the legacy publication L unchanged.
Both branches keep the primary entry and its time class and drop the concluded value.

`rearmProjections` models both `rearm` and `sealRecord`: each snapshot-changing write of an existing record advances generation by 1, except a restoring-only write.
Creation goes from 0 to 1.
The build before's snapshot hash ignores `ext`.
Restoring legacy `ext` with matching groups advances nothing; restoring different groups after the legacy publication advances once.
Marker-only changes and repeated writes advance nothing.
A write that changes only the primary time class follows `classRearms` (below).
With active evidence the measured restore republishes at prior + 1.
Without active evidence, and for a legacy record the series first bridges after its first commit, guard entry is prior + 1, repeated guarded writes and a bare answer stay there, and release and publication are prior + 2.
The published entry remains separate from the projection; an outstanding claim retains its own generation through re-arms.

`legacyCarryMasked(p)` models a metadata-only write by the build before.
It drops `ext` and the concluded value while retaining the masked primary CI entry and its time class, moves no generation and adds no evidence input.
The record stays legacy.

### Primary entry time class

Each PR's primary entry keeps `timeClass`: `TIME_ABSENT`, `TIME_STARTED` or `TIME_COMPLETED`.
With the entry's run id it names exactly the replay rig's empty string, `startedAt(id)` or `completedAt(id)`; the model adds no clock, time input or time bound.
`other`, `Record`, `Run`, held and full rows and revision text keep no class, and the bridge reads none: the class is not source evidence.
`projectionOf` derives it from the named run's own unmasked status: absent or queued has no time, in progress has the start, completed has the completion, and an unresolved run has none.
Masking changes the entry's status and conclusion, not its class, so a guarded queued run displays in progress with no time.
`project`, `restorePull` and the native summary's deferred write take that derived class; `legacyWrite` takes the incoming observation's own class.
`legacyCarryMasked`, both `legacyObserve` branches, `expire` and read answers that write no PR keep the persisted class.

`checkOf`, `otherCheckOf`, `requiresRestore`, the renew authorization comparison and the frozen snapshot oracle stay time-free, as Go's snapshot hash is.
A class change takes part in re-arming but implies no generation increment by itself.
When the primary id, status and conclusion stay and only the class changes, Go's `diffChecks` reports a re-arm, so the write loses `settlementFrom`'s restore-only exemption.
`rearm` then bumps only a settled record or one the current generation's claim holds, and `sealRecord` bumps only where the time-free hash moved.
`classRearms` therefore advances C once exactly where the write restores a legacy record to a derived one with another App's entry, where `settled(s, l)` holds, or where `claim.present && claim.gen == C`.
Where `rearms` already advances C, the class adds nothing; otherwise C stays, though the PR write still happens and can defer the current summary pass.
Other-App times are not modeled: an `OtherRuns`-only time change writes and does not re-arm.
The build before's `legacyWrite` hashes neither side's `ext`, so its class-only write advances C only where the record is settled or its claim is current, even when it drops another App's entry.
This rule covers the current verify-off rig only: its stores never set `WithVerify`, its claim checks refuse `Claim.Verify`, and no writer creates `Ext.Publishing`.
The current-claim case does not cover production publishing marks without a claim; a verify-on, give-up or release extension needs its own model scope and proof.

### Concluded value

Each PR's primary entry keeps `concluded`, the run it keeps below its own (`Check.Concluded`): an id and a conclusion, or `NO_CONCLUDED`.
This build stores it when it writes the record; the build before neither keeps nor hashes it.
The model's conclusion domain has no skipped conclusion, so the value never decides a group or a settlement entry; it takes part in the snapshot, re-arming and the bridge.
`projectionOf` derives it from the record and the value of the record the write replaces (the carried value).
An entry projected completed concludes and keeps none.
An entry projected in progress, also for an unresolved or guarded run or for a shared name masked by the other App's run, keeps the higher id of the highest readable run below it (completed, neither unresolved nor guarded) and the carried value.
The carried value counts only below the entry, where its run is neither unresolved nor guarded and the series holds that run not completed or completed with the carried conclusion.

Every change that bridges the PR records meets each record's carried value with the series' run of its id, after the change's own input, so a completion of that run in the same change meets it too (`carryConcluded`):

- Against a run the series has not seen complete it changes nothing: it adds no run, no App and no guard, and only competes for `concluded`.
- Against a completed run with the same conclusion it changes nothing.
- Against a completed run with a different conclusion it is a second completed observation of that run, a sparse one since it keeps no App: the run becomes unresolved at this version and asks a read, and `concluded` takes neither value.
- Against an unresolved run it leaves the run unresolved.

In the last two cases the record keeps the value in `carriedConflicts`, by run id and exact conclusion, until the series expires; a carried value equal to a kept entry changes nothing, also after a read settles the run.
A bare read answer and an expiry write no PR projection, so neither recomputes a stored value.
`concludedRearms` advances C once for a write of this build whose stored value differs, a regain of a value the build before dropped included, as `sealRecord` does.
The model's records that keep a value have a primary that is not completed or is projected in progress, so no settlement or claim stands at that snapshot, and the restore that moves no generation, which needs a settled or claimed skipped primary, is left to the Go tests.
`requiresRestore` and the renew comparison read no concluded value: they run only on a record whose stored primary is completed, which keeps none, and a derived value is set only where the derived primary is not completed, which they compare already.
Skipped primaries, the whole-read hold, partial and unreadable answers against the value and the holds, repeated expiry, late completion and records from both older writers are covered by Go tests, not by the model.

## State and actions

| State | Meaning |
| --- | --- |
| `github` | Source run states, the one conclusion change, all observations, listed PRs and whether the name has two Apps. |
| `record` | Current evidence series, its first version (S1), working source fields, provenance, holds, last full rows, each run's read time and boundary, guards, name's run, completeness, read ask, kept carried-conflict entries and the pull requests its committing changes bridged or wrote. |
| `seq` | Last committed head version, retained across expiry. |
| `reached` | Highest genuine source statuses and resolved failures reached in the current series, and the name's highest id/source status. |
| `reads` | Number of reads begun and at most one pending snapshot, its time and source boundary. |
| `sender` | Owed frozen revisions, the publication awaiting a mark and the last published revision. |
| `projections` | Each PR's persisted primary and other-App entries, the primary entry's time class and concluded value, marker flags and legacy flag. |
| `settlements` | Each PR's generation, explicit claim `{present, gen}`, publication snapshot, highest published rank and emission-time `passSafe` observation. |
| `legacySettlements` | The build before's separate publication channel. |
| `events` | Expiry and crash counts. |
| `mbtStep` | Last concrete leaf and only its explicit arguments; always `MBT_IDLE` finitely. |
| `settlementEmissions` | This transition's actual settlement emissions, in PR order; always empty finitely. |

`step` chooses GitHub advances or a conclusion change; `rerun` or `secondApp`; `listOnSecondPullRequest`; `recreate(o)` or `observe(o)`; `expire`; `startRead`; `answerRead(rd)`, `answerPartialRead(rd)` or `answerUnreadable(rd)`; `legacyWrite(p, o)`, `legacyObserve(p)` or `legacyCarryMasked(p)`; revision publication/crash; or settlement publication/crash.
`recreate` and `observe` bridge before taking the webhook and update every listed PR even for an equal or older webhook.
`answerRead`, `answerPartialRead` and `answerUnreadable` bridge but name no PR.
A summary pass with nothing to publish changes nothing.
The settlement crash preserves both PRs' claimed generation/snapshot identities; it models the store/claim/mark boundary, not transport durability.
The Go replay must use real PR identities and operations, not insert a synthetic delivery or PR-free observation to conceal a mismatch.

| Action | Replay operation |
| --- | --- |
| `secondApp` | A distinct `app_id` for a second App's run of the same name. |
| `answerPartialRead` | `RecordPartialAnswer` with a nonempty cause. |
| `legacyCarryMasked` | A frozen main-shaped `MarkVerified` metadata-only conditional KV rewrite, not head `Writer.MarkVerified`, `update` or `sealRecord`; it asserts a moved KV revision, unchanged generation and primary CI entries, schema 1, no `ext` and zero new evidence input. |

## Properties and witnesses

The five hold properties are:

- `sourceNeverAhead`: every source-established run's status is at most GitHub's current status for that run; imported displays and unconfirmed held lower bounds do not establish source status.
- `settlementsNeverBackward`: each PR's publications retain the highest published run/group rank, preserve generation/snapshot identity and never pass an unresolved or guarded entry.
- `revisionsNeverBackward`: owed revision sequences and source texts move forward within a series; the last published source text is not lost from current evidence in that series; a resend retains its exact frozen text and sequence.
- `settlementGroupsSafe`: the emission-time group check below.
- `neverBackward`: the conjunction of `recordNeverBackward`, `revisionsNeverBackward` and `settlementsNeverBackward`.

`recordNeverBackward` requires genuine source statuses, including sparse source facts, and the name's id/source status not to fall.
A resolved source failure cannot later become resolved success within its series, including through an unresolved interval.
`revisionsNeverBackward` has no `ABSENT` exemption.

`settlementGroupsSafe` checks every authorization of a settlement emitted by this build.
At each emission, `settle` records in `passSafe` whether a passing group would hide a failure, an unresolved run or a guarded run among any App's newest runs of the name in live evidence, including the emitted entry's own App.
It checks the whole name, not just run IDs surviving in the PR projection.
It does not compare an old publication against evidence received later.
It also checks crash resends at their actual emission.
The build before's own publications remain on the separate `legacySettlements` channel.

The five witnesses remain `expiredAndMadeAgain`, `readAnswered`, `crashBetweenPublishAndMark`, `rerunOnOneSHA` and `oneSHAOnTwoPullRequests`.
Each has its own scripted `run` test.
The rerun witness uses one App; the shared-name tests use two.

## Scripted tests

The scripted suite covers witnesses, source ordering, read ordering, crashes and both bridge paths.
The preserved replay prefixes cover seed `0x51a9` traces 2, 3, 8 and 11 and seed `0x51a7` traces 0, 6, 7 and 11.
Their assertions distinguish working source facts from unconfirmed display lower bounds and retained full revision rows.
An equal read that first confirms a sparse completion records read provenance and supplies its full row.
A read omitting a held rerun keeps its genuine sparse source state, omits it from revision text without a prior full row and keeps the read ask.

| Test | Required case |
| --- | --- |
| `aSettledFailureCannotPassAfterAnUnresolvedIntervalAndExpiryTest` | Failure, conflicting success, expiry, late success: the surviving marker guards the new series and no pass publishes. |
| `aBuildBeforeWriteAfterExpiryIsGuardedTest` | Legacy overwrite after expiry, its separate publication, Option X and release after a qualifying read. |
| `aBuildBeforeWriteBeforeExpiryIsGuardedAfterItTest` | Legacy overwrite before expiry without a restoring new write. |
| `aBuildBeforeWriteBeforeExpiryIsRestoredByANewWriteTest` | Legacy overwrite before expiry followed by a new projection-only restore. |
| `aNewWriteBetweenTwoExpiriesKeepsTheGuardTest` | Intervening new write and second expiry re-stamp above a pre-expiry boundary. |
| `residualAAPassWaitsForAQualifyingReadTest` | Never-published failure, conflicting success, expiry and equal-time legacy success overwrite: no pass before a qualifying read. |
| `residualBASharedNameSettlesFailedAfterAWholeReadTest` | Publish App A's lower-id failure, then observe App B's higher-id pass without marking its new generation. After expiry the old loop settles that unsettled C=2 at L=2, dropping `other_runs`; Option X and a whole read recover the shared-name failure at P=4 > L=2. |
| `aLowBoundaryReadLeavesTheGuardTest` | An answer containing the run but below its guard does not clear it. |
| `anUnreadableAnswerLeavesTheGuardTest` | Unreadable answer clears no guard. |
| `aPartialAnswerHoldingTheRunClearsTheGuardTest` | A qualifying partial answer clears the guard without completing the head. |
| `aStaleMarkerAfterABareAnswerIsInertTest` | Bare answer leaves a stale marker; explicit observation refreshes it without another commit or read ask. |
| `thePublishGateHoldsALowBoundaryReadConflictTest` | A bare low-boundary conflict leaves a stale completed projection; authorization refreshes it without a version or pass. |
| `twoPullRequestsKeepTheGuardTest` | One PR's legacy record and the other's marker retain the same guard. |
| `aSharedNameIsInProgressWhileEitherAppsRunIsUnresolvedTest` | Only App A is marked, but the higher-id primary is also masked until a read. |
| `aSharedNameFailureCannotPassAfterABuildBeforeWriteTest` | Live evidence retains App A's unresolved run when a legacy overwrite drops its entry; restore prevents a backward pass. |
| `anUnpublishedSharedNameUnresolvedRunCannotPassAfterALegacyWriteTest` | An unresolved sibling hidden by a legacy overwrite cannot pass even without an earlier publication. |
| `aResolvedSharedNameFailureCannotPassAfterALegacyWriteTest` | A bare read advances live evidence alone; a real legacy write then drops another App's resolved failure, which restoration recovers before a failed settlement. |
| `aBareReadAnswerCannotHideAnotherAppsFailureInADerivedRecordTest` | A bare answer adds App A's failure while a derived PR record still contains only App B's pass; restoration precedes authorization and commits no source version. |
| `aBareReadAnswerCannotHideASameAppRerunFailureTest` | A bare answer adds the same App's newer failing rerun while its PR record still contains the older pass. |
| `aSameAppRerunCanPassAfterItsOlderFailureTest` | The App's newer passing rerun may settle despite its older failure. |
| `aValidPublishedPassRemainsValidAfterLaterEvidenceTest` | Later unresolved evidence does not retroactively invalidate an earlier valid pass. |
| `aMaskedQueuedProjectionNeverAdvancesKnownSourceProgressTest` | A queued source stays queued under a mask, including after a bare low-boundary answer; a covering queued answer ends the guard. |
| `aLegacyProgressEntryIsNotMistakenForAMaskTest` | An unmarked legacy in-progress entry is still a display: it changes no known source or version; a genuine source observation advances it. |
| `aMaskedProjectionAfterExpiryAcceptsAQueuedReadTest` | A mask surviving expiry imports only a held queued lower bound, omitted from revisions until a queued read confirms it. |
| `aLegacyCompletedEntryStillAdvancesAKnownRunTest` | A genuine sparse legacy completion still advances a known run. |
| `aCarryOfAMaskedEntryIsNotGenuineProgressTest` | Series creation commits once with a genuine sparse queued source held and no prior full row; a metadata-only mask carry and equal webhook commit nothing, but an equal guarded completion still becomes unresolved and asks a read, in the unresolved form a webhook leaves (no conclusion, full, its own revision row); expiry then imports an unconfirmed display until a qualifying read. |
| `aSharedNameMaskImportsNoSourceProgressTest` | A primary masked by another App's marker also imports no source progress after expiry. |
| `aCarriedRevisionRunStaysVisibleUnderASparseLegacyUpdateTest` | A sparse legacy completion retains the published full in-progress row; equal full webhook metadata and its duplicate each commit 0 versions and 0 revisions and leave the hold/read owed, then an equal full read begun below the sparse boundary fills the row with 1 version and 1 revision. |
| `aProvenanceConfirmationCommitsOneVersionAndDuplicatesCommitNoneTest` | An actual unconfirmed display lower bound (`provenance > 0`) stays absent from revision text until the first equal source observation commits 1 version and 1 revision; duplicates commit 0 while the independent guard and read obligation remain. |
| `optionXGenerationsMatchBothEvidenceBranchesTest` | Active restore emits FAILURE at P=3=L+1 and crashes with claim gen 3. After expiry frozen main first reclaims only to C=4/L=2, then settles in its next pass at L=4. The expired Option X branch guards at C=5=L+1 and completes/publishes FAILURE at P=6=L+2; repeats and the bare read add no generation. |
| `identicalUnmarkedResendsDoNotEnableACrashTest` | Both PRs resend identical publications in order; raw unchanged resends cannot enable a crash, and nonsummary calls clear emissions. |
| `aRestorationOnlyCrashPassEmitsNothingTest` | A stale derived record is restored and re-armed without emission; its raw changed pass still enables a crash, and the next pass publishes. |
| `anEqualLegacyRestoreDefersWithoutRearmingTest` | The series' first commit writes PR 1's record; the build before then writes run 1's completion into it (C=2), which a read already gave the evidence. The equal legacy-to-derived conversion defers once, with unchanged sequence/generation (2/2) and no claim or emission, and the next pass publishes at 2. |
| `aRenewedClaimPublishesAfterAHashPreservingBridgeTest` | A derived projection surviving expiry renews and emits in the same pass when the bridge preserves H/C. |
| `aRenewedClaimRefusalRetainsItsGenerationUntilReclaimTest` | A hash-changing pre-publish bridge retains the old claim; the next pass reclaims only and a later pass emits. |
| `aReclaimBeforeAnEqualLegacyRestoreAdvancesOnceTest` | Reclaim plus equal legacy restoration is exactly +1 C, no new claim and no emission. |
| `aReclaimBeforeARearmingBridgeAdvancesTwiceTest` | Reclaim plus a rearming bridge is exactly +2 C, no new claim and no emission. |
| `aClaimedLegacyObserveOnlyReclaimsTest` | Frozen main's claimed pass only reclaims; its next unclaimed pass can publish and mark at C. |
| `aLegacyPrimaryTimestampClearsOnRecreationTest` | After expiry a legacy in-progress write leaves PR 1's run 2 with a start time at C=3; recreation bridges it as a held display, so the derived entry has no time and another App's run 1, a class-only legacy-to-derived restore that advances C once to 4. |
| `aConcludedOlderRunRearmsAQueuedPrimaryTest` | GitHub completes run 1 and creates rerun 2; the record is made from queued run 2 at C=1, then the older completed run 1 arrives: the entry stays queued but keeps run 1 as its concluded value, so C=2, as main's writer re-arms; the same run again and, after expiry, the carried value with queued run 2 and run 1 again keep the value and C=2. |
| `aLegacyRecordFirstBridgedAfterTheFirstCommitIsGuardedTest` | A read answer makes the series and bridges no record; the build before then writes PR 1's record at C=1. The next commit bridges it with active evidence, and Option X's second trigger guards run 1 at that version and asks a read: guard entry at C=2, release by a covering read, completion at C=3 and publication at 3. |
| `anOldReadIsNoProofForALateRecordTest` | The series' first commit writes PR 1's record; a read answers run 1 at boundary 1 (S1). The build before writes PR 2's record, and the commit at version 3 that bridges it guards run 1 at 3, since a read below 3 is no proof; a read at boundary 3 clears the guard. |
| `aSuccessThenAFailureLeaveOneUnresolvedRunTest`, `aFailureThenASuccessLeaveOneUnresolvedRunTest` | From a fresh store, run 1's success and failure in either order leave the same unresolved run, with no conclusion, the same in-progress projection with no time, at seq 2 and C=2; a repeat changes nothing, and a covering read settles the failure. |
| `twoEqualReadsThenADifferingCompletionTest` | Run 1 completes by webhook and takes two read answers equal to it, which change none of its state, then a differing completion makes it unresolved at seq 4 and C=2. Go keeps the later equal answer as the run's equal read, and keeps it when the run turns unresolved. |
| `aReadEqualToTheRunItsOwnBridgeImportsTest` | The build before writes PR 1's completed record with no series; a read begun then makes the series, and its answer equals the run its own bridge imported: it supplies the sparse fact's fields but clears no Option X guard below the guard's version. A covering read clears it, and the run passes at C=1. |

No model-only trace establishes a production outcome.

## Go replay

[`packages/envoy/modelreplay/cifold`](../../../packages/envoy/modelreplay/cifold/) replays concrete `ci_fold` traces (`NORMALIZE = false`) against production `internal/cistore` on real `testnats` through unmodified `modelreplay.Quint(t).Run` and `modelreplay.Replay`.
The manifest registers it as `go_tests` entry `replay` (`^TestTheFoldAgreesWithTheCIFoldModel$`) backing the hold property `foldAgrees`.
All package tests run non-parallel.

For the 18 deterministic schedules named in the plan (`scheduleNames` ends with `aLegacyRecordFirstBridgedAfterTheFirstCommitIsGuardedTest`, `anOldReadIsNoProofForALateRecordTest` and `aConcludedOlderRunRearmsAQueuedPrimaryTest`), the adapter invokes the pinned `quint parse` (`--out` and `--source-map`) on the real `ci_fold.qnt`, verifies single-file closure and `ci_fold_core(NORMALIZE = false) as core`, preserves parsed argument expressions verbatim into single `val` bindings in generated `driver_<scheduleName>` modules, and writes one deterministic `tests/models/ci-fold/ci_fold_schedules.qnt` plus a copied `.github/ci-tools.yaml` inside a canonical `t.TempDir()` under a dedicated `t.Chdir` subtest so nothing is written into the checkout.
Each schedule asserts exact trace length `executableSteps + 1`, resolves `...Of(t)` helper picks against the unique pre-state pending read of time `t`, and compares `mbtStep` against the driver's independently exported `expectedCall`.
Outside that subtest, sampled replay runs the unchanged concrete domain (`ci_fold`, seed `0x51ae`, 12 traces, 200 samples, 20 steps), requiring all 20 leaves (`init` and all 19 protocol leaves) and an observation of run 1 while run 2 is completed.

Decoding resolves exactly one qualified core instance, dispatches only on `mbtStep.leaf`, and rejects unknown fields, stray `action` keys, unexpected map keys, non-neutral unused fields and inconsistent guards or frames before a trace counts as agreement.
Negative controls mutate leaves, arguments and `Read.boundary` across GitHub source, observation/read commit, legacy projection, revision send and settlement traversal transitions, plus unchanged-raw-pass crashes and decoder shape violations.

Go execution keeps real PR identities, removes synthetic pre-summary `Store.Record` writes and the `askAfterExpiry` exception, uses a controlled virtual clock for debounce and claim freshness across separate NATS replica instances on settlement crashes, maps `secondApp` to a distinct `app_id`, `answerPartialRead` to `RecordPartialAnswer` with a nonempty cause, and `legacyWrite`, `legacyCarryMasked` and `legacyObserve` to frozen main-shaped conditional KV writes (schema 1, no `ext`, no check's `concluded` run, zero new evidence writes).
The frozen writer's `Check` declares no `Concluded`, so each write of the build before drops the concluded run of the record it read, as the model's `NO_CONCLUDED` does; the adapter refuses a legacy record that still keeps one.
`legacyWrite` copies frozen main's webhook fold (`applyCheckRun` with its time-aware admission) and its seal, whose hash holds neither side's `ext` nor any time, and writes once by conditional create or update; a current-build store without an evidence bucket would hash the dropped `ext` and add an increment frozen main never adds.
Each step also compares every persisted primary `observed_at` with the empty string, `startedAt(id)` or `completedAt(id)` the model's run id and `timeClass` predict, each primary check's concluded run with the projection's stored `concluded`, the series' S1, the pull requests in Go's bridged set and `written.<series>` key, and its carried conflicts with the model's `first`, `bridged` and `carriedConflicts`, and each run's read boundary with the boundary of the read its model read time names.
Generations are predicted independently (`Go = model - 1` after PR creation), allowing only exact model-matched reclaim-only passes and failing any unexpected `ReclaimSettlement` or any `ReleaseClaim` effect.
Every step compares exact claim presence and `goGeneration(claim.gen)`, and current-generation claims also compare `Claim.Hash` to the frozen snapshot oracle.
Snapshots and dedupe keys are verified by that independent oracle, whose snapshot also hashes the concluded run a projection stores, rather than copied from Go output, and `settlementEmissions` are compared in PR visit order against complete summary payloads and envelopes.
The shared source memo in `packages/envoy/modelreplay/cache.go` remembers source paths and digests rather than parser IR, so each replay process parses the real run chains within the same budget.
No proof, replay or timing pass is claimed from this description alone.

## Planted faults

[`lower-id-replaces-completed`](faults/lower-id-replaces-completed.patch) lets a lower id replace the name after completion.
It violates `recordNeverBackward`, hence `neverBackward`.

[`authorization-restore-removed`](faults/authorization-restore-removed.patch) removes both full restoration (`requiresRestore`) and the per-run gate (`or gated(pass.evidence, o)`) from authorization.
It targets `neverBackward`.

[`display-counted-as-source`](faults/display-counted-as-source.patch) counts an in-progress PR display as source-established progress.
It targets `sourceNeverAhead`.

[`live-legacy-restore-removed`](faults/live-legacy-restore-removed.patch) removes full live-evidence restoration while retaining the per-run gate.
It targets `settlementGroupsSafe`.

[`legacy-only-restore`](faults/legacy-only-restore.patch) restricts restoration to legacy records while leaving the per-run gate intact.
A derived record can then publish App B's pass after a bare answer added App A's failure.
It targets `settlementGroupsSafe`.

With full live-evidence restoration present, removing only the per-run gate is an equivalent change on every reachable schedule, including an unrestored build-before record.
With no active evidence, the evidence holds no hidden run and Option X bridges and guards every entry before claim or publish.
With active evidence, any completed primary or other-run entry whose run is unresolved or guarded differs from `projectionOf`, which projects it in progress with no conclusion or selects a newer run ID.
`requiresRestore` therefore always triggers first: full restoration strictly subsumes the per-run gate.
`gated` (`gatesPublish` in Go) stays as a zero-state, defense-in-depth local invariant guard at the authorization boundary, outside accounting, so a future projection-comparison change cannot authorize a completed entry for an unresolved or guarded run.
With the gate-only patch planted, all 46 scripted tests passed at exit 0.

Five Go faults target `foldAgrees` with no search stage:

- [`go-lower-id-replaces-completed`](faults/go-lower-id-replaces-completed.patch) deletes a completed higher-id run of the same name in `foldRuns` when a lower-id observation arrives.
- [`go-live-legacy-restore-removed`](faults/go-live-legacy-restore-removed.patch) drops `restores` from `bridgeRead` while retaining `gatesPublish`.
- [`go-legacy-only-restore`](faults/go-legacy-only-restore.patch) restricts `restores` to legacy records (`derivedExt(st.Ext) == nil`), leaving stale derived records unrestored.
- [`go-equal-source-metadata-clears-held`](faults/go-equal-source-metadata-clears-held.patch) lets an equal full webhook observation clear `Held` and `LastFull` in `takeRun` without bypassing guard semantics.
- [`go-display-confirmation-noop`](faults/go-display-confirmation-noop.patch) makes an equal-status source observation against an unconfirmed display lower bound (`LowerBounds`) return `false` in `takeRun`.

## Bounds and omissions

| Bound | Value | Coverage |
| --- | --- | --- |
| `MAX_SEQ` | 4 | Failure, conflict, recreated guard and resolving read; the source/display tests fit the same bound. |
| `MAX_READS` | 2 | Sequential low-boundary/unreadable answer followed by a qualifying answer. |
| `MAX_EXPIRIES` | 2 | Guard re-stamping after an intervening new write and a second expiry. |
| `MAX_CRASHES` | 1 | Crash before either loop's mark. |
| Conclusion changes | 1 | One run's success changes to failure. |
| `SLOTS` | 2 | Two frozen owed revisions, with backpressure before a third. |
| Runs / PRs / names | 2 / 2 / 1 | Rerun or two Apps sharing one name, and one head listed by two PRs. |
| Generations / claim | Three ranked positive names C/P/L; present K aliases P, absent K is 0 | Joint normalization after raw writers; reclaim plus bridge may temporarily reach C=5. |

The model omits exact times, individual required metadata fields, `EqualReads` bookkeeping, statuses, suites, workflow runs, size refusals, revision coalescing, activation/settings and accounting.
Only each PR's primary entry keeps a finite time class, which with its run id names the rig's one start or one completion of that run.
`held` and `full` abstract the required fields: full source confirmation supplies them without losing the last carried full row while held.
An unknown held run stays omitted from revisions, even when genuine sparse source facts establish its working status.
It also omits guard telemetry and the distinction between `AskReason` and the request key except for the unreadable-answer renewal abstraction.
There is at most one read in flight.
The legacy settlement hash is abstracted by its generation mark.

Go records each equal completed read answer of a run (`EqualReads`), counts it as proof at a boundary at or above the constraint's version, and compares later input against it.
The model keeps a read time and boundary only where a read resolves a run or confirms a held one.
By the following source reasoning, not a run, no equal read changes a guard or an order in the model's domain:

1. The second trigger's constraint version is the bridging version, above the boundary of every read answered before it, so neither an equal read nor a resolving read proves a late record.
2. A marker or a first-commit Option X record constrains at S1, and the series' first commit bridges before it takes any read answer. A marker that first appears later comes from a record this build wrote in the series, whose run is then already guarded, unresolved or resolved by a read the model records.
3. One read is in flight at a time, and the record held the completion when the equal read was answered, so the next read's boundary covers that completion's version: `settledByRead` and Go's later-read-wins rule both give newer.

The replay still checks each Go `EqualReads` entry: it must name a read the model began, at that read's boundary, and that read's answer of the run must match the model's state, so a wrong entry fails even where it changes no guard or order (`TestAnEqualReadAgreesWithTheReadItNames` holds its controls).

## Commands

From the repository root:

```sh
go -C tools run ./models/cmd/models validate
go -C tools run ./models/cmd/models run ci-fold --depth ci --jobs 4 --enforce-limit
go -C packages/envoy test -count=1 -timeout=180s -parallel=1 -run '^TestTheFoldAgreesWithTheCIFoldModel$' -v ./modelreplay/cifold
```

`tests/models/README.md` describes the pinned tools and reports.
TLC needs `MODELS_JAVA=1` and runs in CI or a build Job, not a development pod.
