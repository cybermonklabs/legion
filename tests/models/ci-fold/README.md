# CI evidence fold

[`ci_fold.qnt`](ci_fold.qnt) models the fold of one head's CI evidence in Envoy's listener: the evidence record keyed and ordered by each check run's source, its revisions, each pull request's current persisted projection, and the settlements published from those projections.
It describes the re-keyed fold in `packages/envoy/internal/cistore`, using the contract in `packages/envoy/cievidence`.
Its order of one check run follows `cievidence.CompareRun` case by case (`compareRun`, `settledByRead`), and the name's run follows `cievidence.NewestRunOfName`: the higher check-run id is the newer run of the name.

## What it covers

One head, with two check runs of one name: run 2 is GitHub's rerun of run 1.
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
A read answer always commits a version and makes the record complete in the model's metadata abstraction; where the store holds no record, it starts a new series.
A bare read answer names no pull request and updates no PR projection.
It asks another read only for unresolved evidence, not merely because it created a series.

Before ordering an observation or a read answer, the bridge folds the current persisted PR projections by check-run id, in PR order 1 then 2.
Each projection keeps the name's highest run id, its status and its conclusion.
An unresolved completed run projects as `in_progress` with an empty conclusion, matching `evidenceCheck`; the projection does not retain that run's unresolved flag or its former conclusion.
These projections survive evidence expiry independently of the last published settlements.
The bridge takes a newer projected state as an observation with read time 0 and the new version's sequence for a completion.
It asks a read when it takes a projected state; equal and older projected states change nothing.
A read answer that finds no record also orders against these projections.
It cannot discard a higher id or settle a differing completion taken after its boundary.

Each committed version freezes its text, the record's projection, in an owed revision.
The revision loop publishes the owed revisions in sequence order, the first one at a time.
A head owes at most two revisions: a third change waits before it commits.
A crash before the mark leaves the revision owed, and its resend carries the same sequence and text.

The summary loop settles each pull request from its own persisted projection, not directly from the newest evidence record.
It waits for the projected run to complete; it does not wait for evidence completeness.
A projection change re-arms a published or claimed generation once, while further changes before its next claim keep that generation.
The claimed/published entry remains separate from the projection, so a crash before the mark can resend the same generation and snapshot.

Before claiming or publishing, `bridgeRead`, `bridgeBeforeClaim` and `bridgeBeforePublish` test whether the evidence accounts for that PR's projection.
If not, the bridge folds the PR projections into the evidence and writes that PR's projection again; a claim retries on a later pass.
If the evidence already accounts for it, a newer evidence version alone does not refresh the projection.
The model visits the two PRs in order and represents these real bridge writes.
It inserts no synthetic webhook observation before publication and adds no historical settled-only snapshot or settlement-side run-id guard.

## What it leaves out

- Apps: every run is of one App, so the key by App id is not modelled.

- Times: an observation is its status and conclusion; two completions of one conclusion at different times are one observation here.

- Commit statuses, check suites and workflow runs.

- The bridge's missing-field metadata: a held run can retain its App id but lacks other required fields, and revisions omit it until a read supplies those fields.
  The model represents the bridge's source ordering, read ask and completed-state boundary, not its `Held` flag, metadata enrichment, `EqualReads` bookkeeping, omitted revision rows, or completeness lost solely through held metadata.
  In particular, a read that leaves a bridged run absent can leave Go incomplete while this abstraction says complete.
  This abstraction does not permit a replay to replace a current projection with a published settlement or to hide a status, conclusion, boundary or required-read disagreement.

- Joining changes into an unsent revision after a failed send or while the setting is off, the setting itself, per-head activation and the hourly accounting.

- GitHub changes after the expiry: the record expires seven days after its last change, and the model stops GitHub's changes there; what GitHub sent before still arrives.

- The read request's key: the record's `readAsked` stands for it, and a read can begin whenever no read waits for its answer, as a fold's ask, a verify request or a backfill begins one.

- Two reads in flight at once: a read begins once the read before it has its answer, so a later read's answer never arrives before an earlier one's.
  `compareRun` keeps CompareRun's case for that order, which `cievidence`'s own tests hold; two reads in flight together would multiply the reachable states several times over.

- A read that GitHub refuses, and a record over its size bound.

## State

| Variable | What it is |
| --- | --- |
| `github` | Each run's state on GitHub (`ABSENT` before the rerun creates run 2), whether the one conclusion change happened, every observation sent, and the pull requests that list the head. |
| `record` | The evidence record: whether the store holds one, its series, each run's `status`, `conclusion`, `unresolved`, `read` (the read time of the read answer its completed state came from, 0 for an observation) and `seq` (the version that took its completed state or marked it unresolved), `named` (the name's run), `complete` and `readAsked`. |
| `seq` | The head sequence: the version of the last committed change. |
| `reached` | A ghost for the property: the highest status each run reached in the current series, the ids that reached a resolved completed failure, and the highest (check-run id, status) of the name's run. |
| `reads` | How many reads began, and the reads not yet answered, each with its read time, its boundary and GitHub's state of each run when it began. |
| `sender` | The owed revisions in sequence order, each with its series, sequence and frozen text, and the one published before a crash and not marked. |
| `projections` | Each PR's current persisted name entry: run id, status and conclusion, independent of publication and retained across evidence expiry. An unresolved completion is stored as in progress with no conclusion. |
| `settlements` | Each PR's current generation, claimed/published entry (the snapshot in this one-name scope), publish mark, highest published `entryRank`, and last publication on its topic. `entryRank` orders by id first, then `success` before `failure` for the same id. |
| `events` | How many expiries and crashes happened. |

## Actions

The step takes one action of each kind below.
`modelreplay.Quint` records each action's name and nondeterministic picks, so the Go replay of the model (`packages/envoy/modelreplay/cifold`, later) maps each action to one call of the fold and compares the state variables after it.

| Action | What it does | The replay's call |
| --- | --- | --- |
| `advance(id)` | A run moves from queued to in progress, or from in progress to completed with `success`. | None: GitHub's side; later observations and read answers carry it. |
| `changeConclusion(id)` | The run's App changes a completed run's conclusion to `failure`, once. | None. |
| `rerun` | A rerun on one SHA: GitHub makes run 2, queued, once run 1 has completed. | None. |
| `listOnSecondPullRequest` | One SHA on two pull requests: pull request 2 lists the head. | None: later observations list pull request 2 (a webhook's `pull_requests`). |
| `recreate(o)` | Bridge the current PR projections into a new series, fold `o`, ask a whole read and update the projections of the PRs `o` names. | The webhook path's fold of `o`, retaining the real listed PR identities and bridge. |
| `observe(o)` | Bridge then fold `o`; update each named PR projection even when `o` is equal or older and commits no evidence version. | The same webhook fold; compare evidence, sequence and persisted PR projections separately. |
| `expire` | Remove the evidence and owed revisions; keep `seq`, PR projections and settlement publication state. | Move the injected lifetime past seven days and run expiry. |
| `startRead` | Begin a read once the previous read has its answer: boundary `seq`, answer GitHub's state now. | Keep the boundary and answer without changing Go's records. |
| `answerRead(rd)` | Bridge then fold the answer, starting a series where needed; change no PR projection. | Dispatch's `RecordAnswer` with no PR number, its boundary and ordered read time. |
| `publishRevision` | The revision loop publishes the first owed revision and marks its acknowledgement. | Let the revision loop send one revision; compare its sequence and record with the first owed revision. |
| `crashBeforeRevisionMark` | The loop publishes the first owed revision, and the listener crashes before its mark. | Hold the mark, stop the listener after the publish, start it again. |
| `publishSettlements` | Visit the persisted PR projections in order; apply a bridge only where evidence does not account for one, otherwise publish a ready pending generation and mark it. | Run the actual summary loop without an extra `Store.Record` or `RecordRuns` refresh; compare envelopes, generations and snapshots. |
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
  The last settlement published on its topic is of its generation or an earlier one, and of its generation it carries its entry; no settlement passes an unresolved run.

## The witnesses

Each witness is a state observation that simulation must reach at the `ci` depth.

- `expiredAndMadeAgain`: the record expired, and an observation or a read answer made it again, in series 2.

- `readAnswered`: a read answer made the record complete.

- `crashBetweenPublishAndMark`: the revision loop published a revision and crashed before its mark; the revision is still owed.

- `rerunOnOneSHA`: the one record holds both runs of the name and names the rerun.

- `oneSHAOnTwoPullRequests`: both pull requests got a settlement from the one record.

`quint.tests` runs `ci_fold.qnt`'s scripted tests: one walks to each witness, and others cover read ordering, crash recovery and both bridge entry points.
The preserved replay prefixes cover seed `0x51a9` traces 2, 3, 8 and 11, and seed `0x51a7` traces 6 and 7, through each reported disagreement.
They include an older input after an in-progress projection, an equal input that creates a named PR projection without committing evidence, an unpublished completion bridged across expiry, and a queued rerun that a read begun before the rerun must retain.
The recreated-queued cases also preserve seed `0x51a7` trace 0 through state 5 and trace 11 through state 6.
Those two inputs were reconstructed from the unchanged model with the original seed and bounds; both complete action-name sequences matched the surviving lists.

The source-derived recovery candidate publishes a failure, observes a differing success so the PR projection becomes in progress with no conclusion, expires evidence, observes a late success, and attempts settlement without a read answer or extra refresh.
Its scripted test requires `settlementsNeverBackward` and full `neverBackward`; the corresponding real-NATS regression is `TestASettledFailureCannotPassAfterAnUnresolvedIntervalAndExpiry`.
If either fails, keep the trace, states and regression unchanged and report the model and Go outcomes separately before choosing a persistence or settlement repair.
No model-only trace establishes the production outcome.

## The fault

[`faults/lower-id-replaces-completed.patch`](faults/lower-id-replaces-completed.patch) changes `namedRun` so that a later observation with a lower check-run id replaces the name's run once that run has completed.
A late observation of run 1 after run 2 completed then names run 1, and `recordNeverBackward` fails.

## Bounds

The constants keep the reachable states finite and few, so TLC can check the `ci` depth inside its limit.

| Bound | Value | Why each case still happens |
| --- | --- | --- |
| `MAX_SEQ` | 3 | The head commits at most three versions. Each witness needs at most two (a record made, then made again after the expiry; a record made, then a read answer; a record made by run 1, then run 2's queued), a read's settlement of two differing completions needs three, so does a later read's win followed by a stale observation, and the fault's trace needs two (a late completion of run 2 makes the record, and a late observation of run 1 follows). |
| `MAX_READS` | 2 | Two reads, one after the other, so a read can answer the read that the one before it asks again. |
| `MAX_EXPIRIES` | 1 | One expiry, after which GitHub changes nothing. |
| `MAX_CRASHES` | 1 | One crash, before the mark of either loop. |
| Conclusion changes | 1 | One completed run changes from `success` to `failure`, which gives two differing completions of one run. |
| `SLOTS` | 2 | Two owed revisions, so a resend can follow a newer commit. |
| Runs and pull requests | 2 each | A run and its rerun; one SHA on two pull requests. |

## Run it

From the repository root:

```sh
go -C tools run ./models/cmd/models validate
go -C tools run ./models/cmd/models run ci-fold --depth ci
go -C tools run ./models/cmd/models run ci-fold --depth sim --seed 0x51a7 --samples 10000 --steps 20
```

The `exhaustive` stage runs TLC, which needs `MODELS_JAVA=1` (`tests/models/README.md`, "Tools"), so it runs in CI or a build Job.
