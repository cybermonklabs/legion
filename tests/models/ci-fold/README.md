# CI evidence fold

[`ci_fold.qnt`](ci_fold.qnt) models Envoy's fold of one head's CI evidence: source observations, read answers, imported pull-request displays, revisions, per-PR projections and settlements.
The production paths are `packages/envoy/internal/cistore`; source ordering follows `packages/envoy/cievidence`.
`compareRun` and `settledByRead` follow `cievidence.CompareRun`, and `namedRun` follows `cievidence.NewestRunOfName`.

## Concrete and finite entries

`ci_fold.qnt` has one protocol definition, `ci_fold_core`, parameterized by `NORMALIZE`.
`ci_fold` instantiates it with `false` for scripted tests, simulation and concrete replay.
`ci_fold_finite` instantiates it with `true` for exhaustive TLC at both manifest depths.
Both entries declare local `init`, `step`, five hold properties and five witnesses because manifest validation reads declarations in the selected module.
The original 51 `...Test` schedules and their shared run prefix remain once in `ci_fold`, with only `core::` qualification added.
The core retains `QUEUED_1`, `QUEUED_2`, `completed` and the three `...Of` scripted helpers; they declare no variables and are unreachable from the finite entry's protocol or properties.

For each PR, finite states jointly rename the three live generations: current `C = settlements[p].generation`, published `P = settlements[p].published.generation` and legacy `L = legacySettlements[p].generation`.
Zero stays zero; distinct positive values receive their ascending ranks, so `(27,21,27)` becomes `(2,1,2)`.
The maps are never normalized independently.
Initialization is already canonical.
`rearmProjections` retains its sole raw `C + 1` rule; copies and raw branch conditions also stay unchanged.
Only `commit`, non-committing `observe`, `legacyWrite`, `legacyObserve` and the outer `summary` normalize their complete successor tuples.
The summary visits PR 1 then PR 2 before normalization.
There is no cap, saturation, modulo, disabled successor or smaller input domain.
Alternating legacy success/failure writes remain possible indefinitely.

Current generation starts at zero, only increases, and is the source of publication copies, so it is structurally the greatest live name.
Its raw successor is therefore fresh and greater than every retained name.
Joint ranking preserves every within-PR equality, order and zero test, including an invalid tuple with a published name ahead of current.
There are at most three positive stored names (ranks 1..3) and a temporary successor at most 4.
Dropping an unused name may lower a rank; it is not a concrete generation decrease or a publication identity.
No model observer compares generations across PRs or accepts an arbitrary historical generation.
Normalizing after each raw update relates the two interpretations in both directions, preserving protocol-labelled transitions, counterexamples, witnesses and action depths.
Concrete scripts keep their literal generation assertions, including 1..5 and exact `g+1`/`g+2`; replay must never use finite ranks.

The two diagnostic variables below do not enter protocol guards, properties, source ordering, generation normalization or publication decisions.
In the finite instance every leaf writes `mbtStep = MBT_IDLE`, and every transition writes `settlementEmissions = List()`.
Initialization establishes these constants, so each carrier has one reachable value and adds no state-space multiplier.
All other fields keep the bounds listed below; source/reached/revision series require sequence-increasing commits, and settlement `top` is an entry rank, not a generation counter.
Under the current-maximum invariant, each PR has at most 12 canonical C/P/L shapes and both PRs at most 144 before correlations; this is not a measured total state count.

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
A live or cleared guard, an unresolved run or an established read answer proves the run within the series.

The bridge seeds a guard at its current version only if the series has no proof of the run:

- For a run whose id is in the PR record's marker.
- For every run bridged from a legacy record with no active evidence, completed runs included (Option X).

Seeding a guard commits a version and asks a read.
A stale marker within a series seeds nothing, commits nothing and asks nothing.
Expiry removes guard records, so surviving markers and legacy records re-stamp at the next series' first version.
A pre-expiry read cannot clear that new guard.
Only an answer containing the run with boundary at or above the guard version clears it.
A partial answer containing the run can clear it while the head stays incomplete.
An unreadable answer, an answer omitting the run and a low-boundary answer clear no guard.
A completed webhook observation of a guarded run makes it unresolved and asks a read.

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

Before any claim or publish, the summary pass uses one restore path for legacy and derived records.
It rewrites a PR record from live evidence when readiness, groups or snapshot differ from the evidence-derived projection (`requiresRestore`).
The snapshot comparison checks primary and other-run ids, statuses and conclusions.
Marker/schema changes and sequence/listing metadata alone do not defer authorization.
The per-run gate (`gated`) checks completed entries whose own run is unresolved or guarded.
There is no name-wide gate.
The refresh condition is a bridge change, the per-run gate, or a required restore.
A refresh the evidence already accounts for writes only the projection and commits no evidence version.
The claim retries on a later pass.
A non-ready record is not claimed; it still needs a real named write to refresh it after a bare answer.

### Legacy writes and generations

`legacyWrite(p, o)` models the build before folding a webhook observation into PR `p`.
A lower id changes nothing; a higher id replaces the primary entry.
For one id, an equal-or-higher-status state can replace it at an equal time (`observationMayReplace`).
A write drops the marker and `other_runs`, sets `legacy` and represents schema 1.
It never writes evidence.
`legacyObserve(p)` publishes that build's primary-only grouping on a separate channel, outside this build's properties.
Its claim and mark drop `ext` without advancing generation.
Its mark stands while that generation and legacy record remain unchanged.

`rearmProjections` models both `rearm` and `sealRecord`: each snapshot-changing write of an existing record advances generation by 1, except a restoring-only write.
Creation goes from 0 to 1.
The build before's snapshot hash ignores `ext`.
Restoring legacy `ext` with matching groups advances nothing; restoring different groups after the legacy publication advances once.
Marker-only changes and repeated writes advance nothing.
With active evidence the measured restore republishes at prior + 1.
Without active evidence guard entry is prior + 1, repeated guarded writes and a bare answer stay there, and release and publication are prior + 2.
The claimed/published entry remains separate from the projection for crash recovery.

`legacyCarryMasked(p)` models a metadata-only write by the build before.
It drops `ext` while retaining the masked primary CI entry, moves no generation and adds no evidence input.
The record stays legacy.

## State and actions

| State | Meaning |
| --- | --- |
| `github` | Source run states, the one conclusion change, all observations, listed PRs and whether the name has two Apps. |
| `record` | Current evidence series, working source fields, provenance, holds, last full rows, guards, name's run, completeness and read ask. |
| `seq` | Last committed head version, retained across expiry. |
| `reached` | Highest genuine source statuses and resolved failures reached in the current series, and the name's highest id/source status. |
| `reads` | Number of reads begun and at most one pending snapshot, its time and source boundary. |
| `sender` | Owed frozen revisions, the publication awaiting a mark and the last published revision. |
| `projections` | Each PR's persisted primary and other-App entries, marker flags and legacy flag. |
| `settlements` | Each PR's generation, publication snapshot/mark, highest published rank and emission-time `passSafe` observation. |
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
| `residualBASharedNameSettlesFailedAfterAWholeReadTest` | App A's failure, App B's higher-id pass, expiry, legacy loss of `other_runs`, guard and whole-read restoration of failure. |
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
| `aCarryOfAMaskedEntryIsNotGenuineProgressTest` | Series creation commits once with a genuine sparse queued source held and no prior full row; a metadata-only mask carry and equal webhook commit nothing, but an equal guarded completion still becomes unresolved and asks a read; expiry then imports an unconfirmed display until a qualifying read. |
| `aSharedNameMaskImportsNoSourceProgressTest` | A primary masked by another App's marker also imports no source progress after expiry. |
| `aCarriedRevisionRunStaysVisibleUnderASparseLegacyUpdateTest` | A sparse legacy completion retains the published full in-progress row; equal full webhook metadata and its duplicate each commit 0 versions and 0 revisions and leave the hold/read owed, then an equal full read begun below the sparse boundary fills the row with 1 version and 1 revision. |
| `aProvenanceConfirmationCommitsOneVersionAndDuplicatesCommitNoneTest` | An actual unconfirmed display lower bound (`provenance > 0`) stays absent from revision text until the first equal source observation commits 1 version and 1 revision; duplicates commit 0 while the independent guard and read obligation remain. |
| `optionXGenerationsMatchBothEvidenceBranchesTest` | Active-evidence restore publishes at exactly `g+1`; without active evidence the guard write is `g+1`, repeats and a bare answer are stable, and completion publishes at exactly `g+2`. |
| `identicalUnmarkedResendsDoNotEnableACrashTest` | Both PRs resend identical publications in order; raw unchanged resends cannot enable a crash, and nonsummary calls clear emissions. |
| `aRestorationOnlyCrashPassEmitsNothingTest` | A stale derived record is restored and re-armed without emission; its raw changed pass still enables a crash, and the next pass publishes. |

No model-only trace establishes a production outcome.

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

The model omits exact times, individual required metadata fields, `EqualReads` bookkeeping, statuses, suites, workflow runs, size refusals, revision coalescing, activation/settings and accounting.
`held` and `full` abstract the required fields: full source confirmation supplies them without losing the last carried full row while held.
An unknown held run stays omitted from revisions, even when genuine sparse source facts establish its working status.
It also omits guard telemetry and the distinction between `AskReason` and the request key except for the unreadable-answer renewal abstraction.
There is at most one read in flight.
The legacy settlement hash is abstracted by its generation mark.

## Commands

From the repository root:

```sh
go -C tools run ./models/cmd/models validate
go -C tools run ./models/cmd/models run ci-fold --depth ci --stage typecheck --stage test --jobs 1
go -C tools run ./models/cmd/models run ci-fold --depth sim --seed 0x51a7 --samples 1000 --steps 20 --jobs 1
```

`tests/models/README.md` describes the pinned tools and reports.
TLC needs `MODELS_JAVA=1` and runs in CI or a build Job, not a development pod.
