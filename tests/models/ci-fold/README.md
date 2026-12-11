# CI evidence fold

[`ci_fold.qnt`](ci_fold.qnt) models Envoy's fold of one head's CI evidence: source observations, read answers, imported pull-request displays, revisions, per-PR projections and settlements.
The production paths are `packages/envoy/internal/cistore`; source ordering follows `packages/envoy/cievidence`.
`compareRun` and `settledByRead` follow `cievidence.CompareRun`, and `namedRun` follows `cievidence.NewestRunOfName`.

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

A PR record is a display, not a source observation.
`Run` keeps its established source fields (`status`, `conclusion`, `unresolved`, `read`, `seq`) separately from an `Imported` display (`state`, `unresolved`, `seq`).
A run with source status `ABSENT` and a nonempty import is held: its source fields are unknown.
A sparse legacy entry that reports a later state cannot overwrite a known run's source status or erase its established fields.
It remains separate uncertainty, asks a read and can be used by the PR projection through `displayed`.
A differing completed display can make the known source unresolved without replacing its conclusion.

Only `takeRun` takes genuine webhook observations or read answers into source state.
`importRun` takes displays into the separate import.
A source input confirming an import commits one version even when the visible status and conclusion match.
An equal source observation thereafter commits none.
A PR-only projection write also commits no evidence version.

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
`bridgeProjection` recognizes both forms of mask.
A mask changes no known run, including after a bare read answer has made the PR record stale.
If no run is known, the mask imports only a held queued lower bound with no source provenance or invented time, never the raw in-progress placeholder.
A genuine legacy in-progress entry has no marker and is not mistaken for a mask.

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
A whole read answer commits a version and marks the record complete unless an imported display remains unresolved.
A partial answer commits but leaves the record incomplete.
An unreadable answer commits without taking run state or clearing guards; it renews the read only for input its bridge took or a version newer than its boundary.
Bare answers name no PR and update no PR projection.

A revision contains established source state, not an imported display or a guard record.
A held unknown run is omitted, represented by `ABSENT` in the bounded text map.
If an earlier published revision contained a known run, a later imported display cannot remove that run from a later revision in the same series.
The known source stays in the revision while any new display remains separate uncertainty.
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

`rearmProjections` models both `rearm` and `sealRecord`: each changed existing snapshot advances generation once, even if not claimed or published yet.
A mutation that already moved generation is not counted twice.
Restoring legacy `ext` with matching groups advances nothing; restoring different groups after the legacy publication advances once.
Marker-only changes and repeated writes advance nothing.
The model numbers the first nonempty projection generation 1, keeping 0 as the no-publication sentinel; the exact subsequent deltas match the store's rules.
With active evidence the measured restore republishes at prior + 1.
Without active evidence guard entry is prior + 1, repeated guarded writes and a bare answer stay there, and release and publication are prior + 2.
The claimed/published entry remains separate from the projection for crash recovery.

## State and actions

| State | Meaning |
| --- | --- |
| `github` | Source run states, the one conclusion change, all observations, listed PRs and whether the name has two Apps. |
| `record` | Current evidence series, established source fields, separate imported displays, guard records, name's run, completeness and read ask. |
| `seq` | Last committed head version, retained across expiry. |
| `reached` | Highest genuine source statuses and resolved failures reached in the current series, and the name's highest id/source status. |
| `reads` | Number of reads begun and at most one pending snapshot, its time and source boundary. |
| `sender` | Owed frozen revisions, the publication awaiting a mark and the last published revision. |
| `projections` | Each PR's persisted primary and other-App entries, marker flags and legacy flag. |
| `settlements` | Each PR's generation, publication snapshot/mark, highest published rank and emission-time `passSafe` observation. |
| `legacySettlements` | The build before's separate publication channel. |
| `events` | Expiry and crash counts. |

`step` chooses GitHub advances or a conclusion change; `rerun` or `secondApp`; `listOnSecondPullRequest`; `recreate(o)` or `observe(o)`; `expire`; `startRead`; `answerRead(rd)`, `answerPartialRead(rd)` or `answerUnreadable(rd)`; `legacyWrite(p, o)` or `legacyObserve(p)`; revision publication/crash; or settlement publication/crash.
`recreate` and `observe` bridge before taking the webhook and update every listed PR even for an equal or older webhook.
`answerRead`, `answerPartialRead` and `answerUnreadable` bridge but name no PR.
A summary pass with nothing to publish changes nothing.
The settlement crash preserves both PRs' claimed generation/snapshot identities; it models the store/claim/mark boundary, not transport durability.
The Go replay must use real PR identities and operations, not insert a synthetic delivery or PR-free observation to conceal a mismatch.

## Properties and witnesses

`neverBackward` remains the conjunction of:

- `recordNeverBackward`: no genuine source status falls, the name's id/source status does not fall, and a resolved source failure cannot later be resolved success within its series, including through an unresolved interval.
- `revisionsNeverBackward`: owed revision sequences and source texts move forward within a series; the last published source text is not lost from current evidence in that series; a resend retains its exact frozen text and sequence.
- `settlementsNeverBackward`: each PR's publications retain the highest published run/group rank, preserve generation/snapshot identity and never pass an unresolved or guarded entry.

`passNeverHidesEvidence` is an additional hold property.
At each publication, `settle` records in `passSafe` whether a passing group would hide a failure, an unresolved run or a guarded run among any App's newest runs of the name in live evidence.
It checks the whole name, not just entries surviving in the PR record.
It does not compare an old publication against evidence received later.
It also checks crash resends at their actual emission.

The five witnesses remain `expiredAndMadeAgain`, `readAnswered`, `crashBetweenPublishAndMark`, `rerunOnOneSHA` and `oneSHAOnTwoPullRequests`.
Each has its own scripted `run` test.
The rerun witness uses one App; the shared-name tests use two.

## Scripted tests

The scripted suite covers witnesses, source ordering, read ordering, crashes and both bridge paths.
The preserved replay prefixes cover seed `0x51a9` traces 2, 3, 8 and 11 and seed `0x51a7` traces 0, 6, 7 and 11.
Their assertions distinguish source state from its separate surviving display.
An equal read that first confirms an imported completion records genuine read provenance rather than calling the display a webhook observation.
A read omitting a held rerun leaves that run absent from source/revision text, still displayed and asking a read.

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
| `aBareAnswerAddingAnotherAppsFailureRestoresADerivedRecordTest` | A bare answer adds App A's failure to live evidence while a derived PR record still contains only App B's pass; restore occurs before publication, with no source commit. |
| `aSharedNameResolvedFailureCannotBeHiddenByALegacyWriteTest` | Legacy loss of another App's resolved failure is caught by emission-time group safety, not just rank. |
| `aMaskedDisplayDoesNotAdvanceAKnownQueuedSourceTest` | A queued source stays queued under a mask, including after a bare low-boundary answer; a covering queued answer ends the guard. |
| `aLegacyProgressEntryIsNotMistakenForAMaskTest` | Genuine legacy in-progress display remains pending progress, without replacing queued source; a source observation confirms it once. |
| `aMaskedEntryAloneAfterExpiryWaitsForAQueuedAnswerTest` | A mask surviving expiry imports only a held queued lower bound, omitted from revisions until a queued read confirms it. |
| `aSharedNameMaskImportsNoSourceProgressTest` | A primary masked by another App's marker also imports no source progress after expiry. |
| `aPublishedSourceRunSurvivesALaterImportedDisplayTest` | A known run carried by a published revision remains in the next revision when a sparse legacy completion arrives. |
| `aSourceConfirmationCommitsOneVersionTest` | A new held run is omitted until first source confirmation, which commits once; an equal repeated observation commits none. |
| `anActiveEvidenceRestoreAdvancesOneGenerationTest` | Legacy publication, active-evidence restore and repeat: final publication is exactly prior + 1. |
| `aNoEvidenceGuardAndReleaseAdvanceTwoGenerationsTest` | Guard entry is exactly prior + 1, repeated guard/bare-answer writes are stable, release and publication are exactly prior + 2. |

No model-only trace establishes a production outcome.

## Planted faults

[`lower-id-replaces-completed`](faults/lower-id-replaces-completed.patch) lets a lower id replace the name after completion.
It violates `recordNeverBackward`, hence `neverBackward`.

[`publish-gate-removed`](faults/publish-gate-removed.patch) removes only the per-run predicate from authorization, leaving full restoration intact.
Full snapshot restoration also refreshes these completed hidden entries in this atomic model: their derived entry is in progress or has a different id/slot.
The gate-only control does not establish a violation of its manifest target `neverBackward`.

[`restore-legacy-only`](faults/restore-legacy-only.patch) restricts the restore predicate to legacy records while leaving the per-run gate intact.
A derived record can then publish App B's pass after a bare answer added App A's failure.
`aBareAnswerAddingAnotherAppsFailureRestoresADerivedRecordTest` fails specifically on `passNeverHidesEvidence` with this fault.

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
Source provenance abstracts the required fields: a full source confirmation makes them known, and imported displays cannot erase established fields.
A new unknown run remains held and omitted from revisions.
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
