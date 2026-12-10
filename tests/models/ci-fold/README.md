# CI evidence fold

[`ci_fold.qnt`](ci_fold.qnt) models the fold of one head's CI evidence in Envoy's listener: the evidence record keyed and ordered by each check run's source, its revisions, each pull request's current persisted projection, and the settlements published from those projections.
It describes the re-keyed fold in `packages/envoy/internal/cistore`, using the contract in `packages/envoy/cievidence`.
Its order of one check run follows `cievidence.CompareRun` case by case (`compareRun`, `settledByRead`), and the name's run follows `cievidence.NewestRunOfName`: the higher check-run id is the newer run of the name.
It states the recovery of unresolved ordering across evidence expiry and the build before this change (Option X): the marker, the per-series guard record, the publish gate, and the build before's writes and settlements.
The Go fold does not implement that recovery yet; the model states the behaviour its repair follows.

## What it covers

One head, with two check runs of one name.
Run 2 is GitHub's rerun of run 1 by the same App, or, where a second App runs a check of the same name (`secondApp`), App B's run beside App A's run 1.
Two pull requests can list the head, and both settle from its one evidence record.

GitHub's side keeps each run's state and sends an observation of each change.
The observations stay in flight for ever, so each arrives late, in any order and more than once.
A run goes from queued to in progress to completed with `success`; its App can change the conclusion of one completed run to `failure`, once.
For one check-run id, `failure` is therefore a later source state than `success`; this order comes from the model's GitHub truth, not from a general ranking of GitHub conclusions.

The record takes each observation and each read answer by `compareRun`:

- Status first, whether either side is a read answer, so a delayed read of a queued run moves no completed run back.

- An observation with the same status and conclusion as the held state is equal: it commits no version and takes no sequence.

- Two completed observations that differ make the run unresolved, and the record asks a read, unless one of them is a read answer.

- A completed read answer settles a completed state the record took at or before the read's boundary (the run's `seq` at most the read's `boundary`), and is newer.

- A completed state taken after the boundary that differs from the read answer leaves the run unresolved, and the record asks another read.

- An ordinary observation that differs from a read answer the record holds is stale, and makes the run unresolved again.

- Of two read answers that differ, the later read is newer.

Where `compareRun` answers newer, the run takes the incoming state.
Where it answers unresolved, the run keeps the state it held, is marked unresolved, and its `seq` becomes the version that marked it, because the differing state came at that version: a read must have begun after it to settle the run.
Equal and older inputs change no source state.
An equal or older webhook observation can still write the current evidence projection to each pull request it names, without committing an evidence version or publishing a revision.

Each committed change of the evidence record takes the next head sequence `seq`, which never restarts, also across expiry and a new series.
Every observation-created series is incomplete and asks for a whole read, including a first-ever queued observation and every recreation after expiry.
A read answer always commits a version; a whole answer makes the record complete in the model's metadata abstraction, and where the store holds no record it starts a new series.
A partial answer (`RecordPartialAnswer`: the runs read whole, another list not) takes the runs as a whole answer does and leaves the record not complete.
An unreadable answer (`RecordUnreadable`) commits a version that answers the read, takes no run's state, clears no guard and leaves the record not complete; it asks a read again only for a cause newer than its boundary, which is input its own bridge took in or a version committed after the read began.
A bare read answer names no pull request and updates no PR projection.
It asks another read only for evidence it leaves unresolved or guarded, not merely because it created a series.

Before ordering an observation or a read answer, the bridge folds the current persisted PR records by check-run id, in PR order 1 then 2, each record's name entry before its other App's run.
Each record keeps the name's highest run id, its status and its conclusion, and for a shared name the other App's newest run of it (`ext.other_runs`).
An unresolved or guarded completed run projects as `in_progress` with an empty conclusion, matching `evidenceCheck`, and for a shared name the name's entry projects so while either App's newest run of it is unresolved or guarded.
These projections survive evidence expiry independently of the last published settlements.
The bridge takes a newer projected state as an observation with read time 0 and the new version's sequence for a completion.
It asks a read when it takes a projected state; equal and older projected states change nothing.
A read answer that finds no record also orders against these projections.
It cannot discard a higher id or settle a differing completion taken after its boundary.

### The marker and the guard

The marker (`RecordExt.UnresolvedRuns`) is each projected run that the evidence holds unresolved or guarded when this build writes the record, with no held conclusion: the `guarded` flag of the name's entry and of the other App's run.
The evidence keeps a guard record of each run in its series (`guard`, `covered`): a live guard at the version that seeded it, or a cleared one, which stays for the series.
The series holds proof of a run where it holds it unresolved, holds a read answer's state of it, or holds a guard record of it.

- The bridge seeds a guard of a run at its own version only where the series holds no proof of it: for each run the marker holds, and, where the record has no `ext` because the build before wrote it last and the change has no active evidence, for every run of that record, completed runs included (Option X).
  Seeding commits the version and asks a read.

- Within one series a stale marker, which a bare read answer leaves in a record, is inert: it seeds nothing, commits nothing and asks nothing.

- After expiry the new series holds no guard record, so surviving markers and the build before's records re-stamp at the new series' first version, and a read begun before the expiry cannot clear them.

- Only a read answer that holds the run, whole or partial, with a boundary at or above the guard's version clears it.
  An unreadable answer, an answer that omits the run and an answer with a lower boundary leave it.

- A completed webhook observation of a guarded run makes it unresolved and asks a read.

A guarded run projects as in progress with no conclusion, so it never passes.

### The build before

The build before this change writes and settles the same pull request records during a rolling deploy or after a rollback.
It never writes the evidence record.
Its write (`legacyWrite`) folds a webhook observation into the record's name entry by its own rule: a lower check-run id changes nothing, a higher one replaces the entry, and the same id is replaced by a state of an equal or higher status, since the model has no times and that build replaces an in-progress entry with a completion at an equal time (`observationMayReplace`).
Its write drops `ext`, so the marker and the other App's run go, and stores schema 1; a change of the entry re-arms the record.
Its summary loop (`legacyObserve`) settles a completed record by the name's entry alone and publishes on its own channel, which this build's property does not judge; its claim and mark drop `ext` too and move no generation.
A generation it claimed counts as claimed when this build re-arms the record, and while the record stays as it wrote it, its mark of the current generation stands for this build too.
This build's next write restores `ext` from the evidence; it re-arms only where the entry changes, or where the build before settled the current generation and the group differs (`buildBeforesGroupsDiffer`).

### Revisions and settlements

Each committed version freezes its text, the record's projection, in an owed revision; the guard record is not in it.
The revision loop publishes the owed revisions in sequence order, the first one at a time.
A head owes at most two revisions: a third change waits before it commits.
A crash before the mark leaves the revision owed, and its resend carries the same sequence and text.

The summary loop settles each pull request from its own persisted projection, not directly from the newest evidence record.
It waits for the projected runs to complete, the other App's run included; it does not wait for evidence completeness.
The name's group is failed where its entry or the other App's newest run of it failed.
A projection change re-arms a published or claimed generation once, while further changes before its next claim keep that generation; the marker alone changes no snapshot.
The claimed/published entry remains separate from the projection, so a crash before the mark can resend the same generation and snapshot.
A pass with nothing to publish changes nothing.

Before claiming or publishing, `bridgeRead`, `bridgeBeforeClaim` and `bridgeBeforePublish` test whether the evidence accounts for that PR's projection.
If not, the bridge folds the PR projections into the evidence and writes that PR's projection again; a claim retries on a later pass.
The publish gate writes the record again the same way where a completed entry of it maps to a run that the evidence holds unresolved or guarded; it is kept out of the accounting, and a write the evidence already accounts for commits no evidence version.
If the evidence accounts for the projection and the gate does not hold, a newer evidence version alone does not refresh the projection.
The model visits the two PRs in order and represents these real bridge writes.
It inserts no synthetic webhook observation before publication and adds no historical settled-only snapshot or settlement-side run-id guard.

## What it leaves out

- Apps beyond two of one name: the key by App id is not modelled, since each check-run id belongs to one App and every source of a run carries it.

- Times: an observation is its status and conclusion; two completions of one conclusion at different times are one observation here.
  The build before's write therefore replaces an entry of the same id with any state of an equal or higher status.

- Commit statuses, check suites and workflow runs.

- The bridge's missing-field metadata: a held run can retain its App id but lacks other required fields, and revisions omit it until a read supplies those fields.
  The model represents the bridge's source ordering, read ask and completed-state boundary, not its `Held` flag, metadata enrichment, `EqualReads` bookkeeping, omitted revision rows, or completeness lost solely through held metadata.
  In particular, a read that leaves a bridged run absent can leave Go incomplete while this abstraction says complete, and an equal read answer is no proof of a run for the guard here, where `EqualReads` is in Go.
  This abstraction does not permit a replay to replace a current projection with a published settlement or to hide a status, conclusion, boundary or required-read disagreement.

- The guard's telemetry: `LegacyGuardAt`, `LegacyGuardUnreadable`, the seeding log and the gauges.
  The record's `readAsked` stands for `AskReason`; the rule that renews the `ci.ask.` request after an answer is not modelled apart from it.

- Joining changes into an unsent revision after a failed send or while the setting is off, the setting itself, per-head activation and the hourly accounting.

- GitHub changes after the expiry: the record expires seven days after its last change, and the model stops GitHub's changes at the first expiry; what GitHub sent before still arrives.

- The read request's key: the record's `readAsked` stands for it, and a read can begin whenever no read waits for its answer, as a fold's ask, a verify request or a backfill begins one.

- Two reads in flight at once: a read begins once the read before it has its answer, so a later read's answer never arrives before an earlier one's.
  `compareRun` keeps CompareRun's case for that order, which `cievidence`'s own tests hold; two reads in flight together would multiply the reachable states several times over.

- A record over its size bound.

- The build before's settlement hash: its mark of a record it wrote last stands for this build while the record is unchanged, and its claim may republish a generation this build marked.

## State

| Variable | What it is |
| --- | --- |
| `github` | Each run's state on GitHub (`ABSENT` before run 2 is made), whether the one conclusion change happened, every observation sent, the pull requests that list the head, and whether run 2 is a second App's (`shared`). |
| `record` | The evidence record: whether the store holds one, its series, each run's `status`, `conclusion`, `unresolved`, `read` (the read time of the read answer its completed state came from, 0 for an observation), `seq` (the version that took its completed state or marked it unresolved) and guard record (`guard`, the version of a live guard, and `covered`, a guard a read cleared), `named` (the name's run), `complete` and `readAsked`. |
| `seq` | The head sequence: the version of the last committed change. |
| `reached` | A ghost for the property: the highest status each run reached in the current series, the ids that reached a resolved completed failure, and the highest (check-run id, status) of the name's run. |
| `reads` | How many reads began, and the reads not yet answered, each with its read time, its boundary and GitHub's state of each run when it began. |
| `sender` | The owed revisions in sequence order, each with its series, sequence and frozen text, and the one published before a crash and not marked. |
| `projections` | Each PR's current persisted record of the name: the name's entry (run id, status, conclusion), the marker's `guarded` flag of it, `legacy` where the build before wrote the record last, and the other App's run with its own flag, independent of publication and retained across evidence expiry. An unresolved or guarded completion is stored as in progress with no conclusion. |
| `settlements` | Each PR's current generation, claimed/published entry, publish mark, highest published `entryRank`, and last publication on its topic. The entry holds the name's run, its group and whether the evidence held a run of it unresolved or guarded when it was published. `entryRank` orders by id first, then `success` before `failure` for the same id. |
| `legacySettlements` | Each PR's last settlement by the build before, with its generation, on that build's own channel. |
| `events` | How many expiries and crashes happened. |

## Actions

The step takes one action of each kind below.
`modelreplay.Quint` records each action's name and nondeterministic picks, so the Go replay of the model (`packages/envoy/modelreplay/cifold`, later) maps each action to one call of the fold and compares the state variables after it.

| Action | What it does | The replay's call |
| --- | --- | --- |
| `advance(id)` | A run moves from queued to in progress, or from in progress to completed with `success`. | None: GitHub's side; later observations and read answers carry it. |
| `changeConclusion(id)` | The run's App changes a completed run's conclusion to `failure`, once. | None. |
| `rerun` | A rerun on one SHA: GitHub makes run 2, queued, once run 1 has completed. | None. |
| `secondApp` | One name, two Apps: App B makes run 2 of the name, queued, in place of a rerun. | None: later observations carry App B's id. |
| `listOnSecondPullRequest` | One SHA on two pull requests: pull request 2 lists the head. | None: later observations list pull request 2 (a webhook's `pull_requests`). |
| `recreate(o)` | Bridge the current PR records into a new series (Option X and markers seeding guards), fold `o`, ask a whole read and update the projections of the PRs `o` names. | The webhook path's fold of `o`, retaining the real listed PR identities and bridge. |
| `observe(o)` | Bridge then fold `o`; update each named PR projection even when `o` is equal or older and commits no evidence version. | The same webhook fold; compare evidence, sequence and persisted PR projections separately. |
| `expire` | Remove the evidence, its guard records and owed revisions; keep `seq`, PR records and settlement publication state. | Move the injected lifetime past seven days and run expiry. |
| `startRead` | Begin a read once the previous read has its answer: boundary `seq`, answer GitHub's state now. | Keep the boundary and answer without changing Go's records. |
| `answerRead(rd)` | Bridge then fold the answer, clearing each guard it qualifies for, starting a series where needed; change no PR projection. | Dispatch's `RecordAnswer` with no PR number, its boundary and ordered read time. |
| `answerPartialRead(rd)` | As `answerRead`, leaving the record not complete. | `RecordPartialAnswer` with a cause. |
| `answerUnreadable(rd)` | Bridge, starting a series where needed, and commit a version that answers the read; take no run state, clear no guard. | `RecordUnreadable` with the read's boundary and a cause. |
| `legacyWrite(p, o)` | The build before folds observation `o` into pull request `p`'s record, dropping `ext`. | The frozen build-before fold writing that record, which stores no `ext` and schema 1. |
| `legacyObserve(p)` | The build before settles `p`'s completed record by the name's entry on its own channel; its claim and mark drop `ext`. | The build before's summary loop over that record. |
| `publishRevision` | The revision loop publishes the first owed revision and marks its acknowledgement. | Let the revision loop send one revision; compare its sequence and record with the first owed revision. |
| `crashBeforeRevisionMark` | The loop publishes the first owed revision, and the listener crashes before its mark. | Hold the mark, stop the listener after the publish, start it again. |
| `publishSettlements` | Visit the persisted PR projections in order; apply a bridge where evidence does not account for one or the publish gate holds, otherwise publish a ready pending generation and mark it. A pass with nothing to publish changes nothing. | Run the actual summary loop without an extra `Store.Record` or `RecordRuns` refresh; compare envelopes, generations and snapshots. |
| `crashBeforeSettlementMark` | The same pass, with publications left unmarked for recovery at the same identities. | Use one NATS connection/store replica per publication window, not separate OS processes. Control claim freshness explicitly and preserve both PRs' generations and snapshots through recovery; a debounce-timed adapter alone does not prove this. |

A newer evidence record is not a recorded delivery to every PR.
The replay must preserve production PR identities and operations, rather than inserting an observation or selecting PR-free observations to avoid a mismatch.
The settlement crash models the store/claim/mark boundary, not transport durability.

## The property

`neverBackward` (a `hold`, checked in every reachable state) says that no action moves a check from a later source state to an earlier one.
A source state of a check is its status (queued, then in progress, then completed), and the name's run is compared as (check-run id, status), so a rerun's queued after the old run's completed is forward.
For a completed, resolved run of one id, `failure` is later than `success`, because the model permits only that one conclusion change.
It is the conjunction of:

- `recordNeverBackward`: within a series, each run of the record is at the highest status it reached, and the name's run at the highest (check-run id, status) it reached.
  Once an id reaches a completed, resolved failure, the record never holds a completed, resolved success for that id later in the series, including after an unresolved interval.

- `revisionsNeverBackward`: within a series, each owed revision has a higher sequence than the one before it and a text that moves no check back; and a revision published before a crash is still the first owed one, with its sequence and text, so the two published copies of that sequence carry one text.
  Each committed version is owed until its mark and only the first owed revision is published, so two consecutive versions of a series are owed together where the loop lags.
  A completed, resolved failure of one id never becomes a completed, resolved success in the next revision of its series.

- `settlementsNeverBackward`: each pull request's settlements in generation order never move the name to a lower check-run id, or the same check-run id from `failure` back to `success`.
  The ghost `top` retains the highest published `entryRank`, also across expiry; the claimed/published entry must have at least that rank.
  The last settlement published on its topic is of its generation or an earlier one, and of its generation it carries its entry.
  No settlement passes a run that the evidence held unresolved or guarded when it was published: `settle` reads that from the record, so the conjunct is live.
  The build before's settlements are on their own channel, which it does not judge.

## The witnesses

Each witness is a state observation that simulation must reach at the `ci` depth.

- `expiredAndMadeAgain`: the record expired, and an observation or a read answer made it again, in series 2.

- `readAnswered`: a read answer made the record complete.

- `crashBetweenPublishAndMark`: the revision loop published a revision and crashed before its mark; the revision is still owed.

- `rerunOnOneSHA`: the one record holds both runs of the name, of one App, and names the rerun.

- `oneSHAOnTwoPullRequests`: both pull requests got a settlement from the one record.

`quint.tests` runs `ci_fold.qnt`'s scripted tests: one walks to each witness, and others cover read ordering, crash recovery and both bridge entry points.
The preserved replay prefixes cover seed `0x51a9` traces 2, 3, 8 and 11, and seed `0x51a7` traces 6 and 7, through each reported disagreement.
They include an older input after an in-progress projection, an equal input that creates a named PR projection without committing evidence, an unpublished completion bridged across expiry, and a queued rerun that a read begun before the rerun must retain.
The recreated-queued cases also preserve seed `0x51a7` trace 0 through state 5 and trace 11 through state 6.
Those two inputs were reconstructed from the unchanged model with the original seed and bounds; both complete action-name sequences matched the surviving lists.

The source-derived recovery candidate (`aSettledFailureCannotPassAfterAnUnresolvedIntervalAndExpiryTest`) publishes a failure, observes a differing success so the PR projection becomes in progress with no conclusion and the marker holds the run, expires evidence, observes a late success, and attempts settlement without a read answer or extra refresh.
The marker re-stamps a guard at the new series' first version, the late success makes the guarded run unresolved, and no settlement is published; the test requires `settlementsNeverBackward` and full `neverBackward`.
The corresponding real-NATS regression is `TestASettledFailureCannotPassAfterAnUnresolvedIntervalAndExpiry`.
No model-only trace establishes the production outcome.

The recovery tests:

- `aBuildBeforeWriteAfterExpiryIsGuardedTest`: after expiry the build before writes the stale success over the in-progress entry and settles it on its own channel, where its mark stands; the stale success then makes a series, Option X guards the run, the success makes it unresolved, and the failure settles only after a read whose boundary covers the guard and a named write, at a generation above the build before's.

- `aBuildBeforeWriteBeforeExpiryIsGuardedAfterItTest`: the build before writes the stale success while the evidence holds the run unresolved, this build writes nothing before the expiry, and Option X guards the record's run after it.

- `aBuildBeforeWriteBeforeExpiryIsRestoredByANewWriteTest`: the same write, then this build's summary pass, where the publish gate writes the record again from the live evidence with no evidence version and restores the marker, which re-stamps a guard after the expiry.

- `aNewWriteBetweenTwoExpiriesKeepsTheGuardTest`: after a rollback writes the stale success past the first expiry, this build's pass makes a series and guards the run; after the second expiry the marker re-stamps the guard at the new series' first version, above the boundary of a read begun before that expiry, whose answer cannot clear it.

- `residualAAPassWaitsForAQualifyingReadTest` (Residual A): a failure never published, a differing success makes it unresolved, the evidence expires, and the build before writes the stale success over the in-progress entry at an equal time; Option X guards the completed run and no pass is published until a qualifying read returns the failure.

- `residualBASharedNameSettlesFailedAfterAWholeReadTest` (Residual B): App A's lower-id run fails and settles, App B's higher-id run passes and the name settles failed, the evidence expires, and the build before settles App B's pass alone on its own channel and drops `other_runs`; Option X guards App B's run and asks a read, and a whole read restores App A's failure, so the name settles failed again.

- `aLowBoundaryReadLeavesTheGuardTest`: an answer holding the run, with a boundary below the guard, clears nothing.

- `anUnreadableAnswerLeavesTheGuardTest`: an unreadable answer whose boundary covers the guard clears nothing and asks no read again.

- `aPartialAnswerHoldingTheRunClearsTheGuardTest`: a partial answer holding the run, with a boundary that covers the guard, clears it while the record stays not complete.

- `aStaleMarkerAfterABareAnswerIsInertTest`: a bare answer settles the unresolved run within its series and leaves the marker; the stale marker seeds nothing, commits nothing and asks nothing, and an explicit observation settles the projection with the read's failure.

- `thePublishGateHoldsALowBoundaryReadConflictTest`: a read begun before a stale success leaves the run unresolved while the pull request's record still passes it; the publish gate writes the record again and nothing is published.

- `twoPullRequestsKeepTheGuardTest`: the build before writes one of two pull requests after the expiry; its record guards the run, the other's marker finds that guard as proof, and both settle failed after the read.

- `aSharedNameIsInProgressWhileEitherAppsRunIsUnresolvedTest`: while App A's run is unresolved the name's entry is in progress with no conclusion and the marker holds App A's run alone; after a read the name settles failed at App B's run.

- `aSharedNameFailureCannotPassAfterABuildBeforeWriteTest` fails its last expectation.
  App A's run 1 fails beside App B's passing run 2 and the name settles failed at run 2 (generation 1); a stale success makes run 1 unresolved, so the name's entry is in progress; the build before then writes run 2's completion over that entry at an equal time and drops `other_runs`.
  The evidence is live and accounts for the record, and the publish gate checks each completed entry's own run, which is resolved, so the summary pass publishes run 2 `success` at generation 2, and `settlementsNeverBackward` fails.

## The faults

[`faults/lower-id-replaces-completed.patch`](faults/lower-id-replaces-completed.patch) changes `namedRun` so that a later observation with a lower check-run id replaces the name's run once that run has completed.
A late observation of run 1 after run 2 completed then names run 1, and `recordNeverBackward` fails.

[`faults/publish-gate-removed.patch`](faults/publish-gate-removed.patch) removes the publish gate from the summary pass.
A completed entry whose run the evidence holds unresolved or guarded is then settled, so a pass of an unresolved run is published and `settlementsNeverBackward` fails, as in `thePublishGateHoldsALowBoundaryReadConflictTest`.

## Bounds

The constants keep the reachable states finite and few, so TLC can check the `ci` depth inside its limit.

| Bound | Value | Why each case still happens |
| --- | --- | --- |
| `MAX_SEQ` | 4 | The head commits at most four versions. Each witness needs at most two (a record made, then made again after the expiry; a record made, then a read answer; a record made by run 1, then run 2's queued), a read's settlement of two differing completions needs three, so does a later read's win followed by a stale observation, and the fault's trace needs two (a late completion of run 2 makes the record, and a late observation of run 1 follows). The recovery tests need four: a failure and its differing success, the series that a marker or the build before's record guards after the expiry, and the read that clears the guard. |
| `MAX_READS` | 2 | Two reads, one after the other, so a read can answer the read that the one before it asks again. |
| `MAX_EXPIRIES` | 2 | Two expiries, so a marker that this build wrote between them re-stamps a guard after the second. GitHub changes nothing after the first. |
| `MAX_CRASHES` | 1 | One crash, before the mark of either loop. |
| Conclusion changes | 1 | One completed run changes from `success` to `failure`, which gives two differing completions of one run. |
| `SLOTS` | 2 | Two owed revisions, so a resend can follow a newer commit. |
| Runs and pull requests | 2 each | A run and its rerun, or two Apps' runs of one name; one SHA on two pull requests. |

## Run it

From the repository root:

```sh
go -C tools run ./models/cmd/models validate
go -C tools run ./models/cmd/models run ci-fold --depth ci
go -C tools run ./models/cmd/models run ci-fold --depth sim --seed 0x51a7 --samples 10000 --steps 20
```

The `exhaustive` stage runs TLC, which needs `MODELS_JAVA=1` (`tests/models/README.md`, "Tools"), so it runs in CI or a build Job.
