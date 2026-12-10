# CI evidence fold

[`ci_fold.qnt`](ci_fold.qnt) models the fold of one head's CI evidence in Envoy's listener: the evidence record keyed and ordered by each check run's source, its revisions, and each pull request's settlement derived from it.
It models the re-keyed fold of the contract in `packages/envoy/cievidence`, not the arrival-ordered fold of `packages/envoy/internal/cistore` it replaces.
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
Equal and older change nothing.

Each committed change of the record takes the next head sequence `seq`, which never restarts, also across the expiry and a new series.
A record that an observation makes for a head the store holds no record of starts a new series and is not complete.
It asks a read if the bridge holds a run or the observation is not a run's first state (queued).
A read answer always commits a version and makes the record complete; where the store holds no record, it starts a new series.

Before either action orders its incoming observation or read answer, the bridge seeds the new series with each pull request settlement record's entry, by check-run id, in pull request order 1 then 2.
Each entry becomes a held completed run with its settled conclusion, read time 0 and `seq` equal to the new version.
The bridge asks a read and leaves an observation-created record incomplete.
The model omits App ids and other missing fields, so it represents the hold through that read request and the seeded run's boundary, rather than a separate metadata flag.
A differing late completion makes the held run unresolved and never ready; a read begun after that version settles it.
A read answer that finds no record also orders against these seeds: an older answer cannot discard a settled higher id or resolve a differing conclusion taken after its boundary.
Within a series the settlement entries already came from the one evidence record, so they need no second bridge step.

Each committed version freezes its text, the record's projection, in an owed revision.
The revision loop publishes the owed revisions in sequence order, the first one at a time.
A head owes at most two revisions: a third change waits before it commits.
A crash before the mark leaves the revision owed, and its resend carries the same sequence and text.

The summary loop settles each pull request that lists the head from the one record: the name's entry is the whole run of the highest check-run id.
A settlement waits for the name's run to complete and to be resolved, since an unresolved run is projected in progress and never passes; it does not wait for the record to be complete.
Each pull request's generation only grows, and a crash before the mark publishes the same generation and entry again.
There is no settlement-side check-run-id guard: the bridge and the fold's highest-id projection keep the record's named id at least as high as every settlement entry it seeded.

## What it leaves out

- Apps: every run is of one App, so the key by App id is not modelled.

- Times: an observation is its status and conclusion; two completions of one conclusion at different times are one observation here.

- Commit statuses, check suites and workflow runs.

- The bridge's missing-field metadata: held runs lack App ids, times and output in the build before this one, and full revisions omit those runs until a read supplies the fields.
  The model checks the bridge's source ordering, read request and boundary, not metadata enrichment or omission from the revision's text.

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
| `settlements` | Each pull request's settlement record: generation, the name's entry, whether its publish is marked, the highest (check-run id, conclusion) rank it reached, and the last settlement published on its topic. `entryRank` orders by id first, then `success` before `failure` for the same id. |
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
| `recreate(o)` | The bridge holds each settlement entry in a new series, then orders observation `o` against it. | The webhook path's fold of check run `o`, including the bridge; compare `record` and `seq`. |
| `observe(o)` | An observation reaches the record; an equal or older one changes nothing. | The same fold; an equal or older `o` commits no version and publishes no revision. |
| `expire` | The record's expiry: the record and its owed revisions go; `seq` and the settlement records stay. | Move the injected lifetime past seven days and run the expiry. |
| `startRead` | A read begins, once the read before it has its answer: its boundary is `seq`, and its answer is GitHub's state now. | None: the replay keeps the boundary and the answer. |
| `answerRead(rd)` | The answer of read `rd`, after any observations; when no record exists, the bridge seeds its new series first. | Dispatch's writer records `rd` as a read answer, including the bridge where needed, with its boundary and a read time ordered by `rd.time`. |
| `publishRevision` | The revision loop publishes the first owed revision and marks its acknowledgement. | Let the revision loop send one revision; compare its sequence and record with the first owed revision. |
| `crashBeforeRevisionMark` | The loop publishes the first owed revision, and the listener crashes before its mark. | Hold the mark, stop the listener after the publish, start it again. |
| `publishSettlements` | One pass of the summary loop: a new generation for each listed pull request whose entry changed and whose record is ready, and each settlement left unmarked published again; all marked. | Let the summary loop settle the head; compare each envelope's generation and the name's entry. |
| `crashBeforeSettlementMark` | The same pass, and a crash before its marks. | Stop the listener after the summary loop's publish and before its mark, start it again. |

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
  The ghost `top` retains the highest `entryRank` reached, also across expiry; the current entry must have at least that rank.
  The last settlement published on its topic is of its generation or an earlier one, and of its generation it carries its entry; no settlement passes an unresolved run.

## The witnesses

Each witness is a state observation that simulation must reach at the `ci` depth.

- `expiredAndMadeAgain`: the record expired, and an observation or a read answer made it again, in series 2.

- `readAnswered`: a read answer made the record complete.

- `crashBetweenPublishAndMark`: the revision loop published a revision and crashed before its mark; the revision is still owed.

- `rerunOnOneSHA`: the one record holds both runs of the name and names the rerun.

- `oneSHAOnTwoPullRequests`: both pull requests got a settlement from the one record.

`quint.tests` runs `ci_fold.qnt`'s `run` tests: one walks to each witness, and others hold a read's settlement of two completions, the later read's win and a stale observation after it, a completion after a read's boundary, a settlement published again after a crash, and both bridge entry points after expiry.
The bridge tests cover a late success against a settled failure, a stale read answer against a failure seeded after its boundary, and a read begun before the settled rerun existed.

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
