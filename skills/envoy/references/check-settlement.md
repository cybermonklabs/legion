# Ordering pull request check settlements

Read this when you write or review code that consumes `pr.<n>.checks` settlements and must decide which of several settlements of one commit is current.
The Legion daemon's implementation is the reference: `CompareAttemptSets`, `ClassifySettlement`, `EffectiveOutcome` and `ApplySettlement` in `packages/daemon/internal/classify` of cybermonklabs/legion.

## What a settlement carries

- A commit can settle more than once.
  A later settlement can carry `superseded_settlement: "true"`, and an exact copy can arrive.

- `check_runs`, the attempt set: the latest GitHub check-run id per check name, sorted by name.
  `generation`: the listener record's state version.
  `snapshot`: the record's hash.

- Each `check_runs` entry is `{name, id, conclusion}`.
  `conclusion` is GitHub's own word for that run (`success`, `skipped`, `neutral`, `timed_out` and the rest, and a word GitHub adds later), absent where the record holds none and from every entry a listener of an earlier release sends.
  Show a check by its word, and order and decide by the ids and the status groups.
  The `skipped` group names each check whose run GitHub concluded `skipped` or `neutral`; neither proves a pass.
  A `skipped` run ran nothing on the commit, and a `neutral` run ran and proved nothing: read the word to tell them apart.
  A listener of an earlier release puts a `neutral` run in `passed`.

- Two GitHub Apps can each run a check of one name.
  `check_runs` then names the run of highest id among them, whole: its id and its word are that one run's.
  The name is in `failed` where any App's newest run of it failed, else in `cancelled` where any App's newest run of it was cancelled, else in the group of the run `check_runs` names.
  A listener of an earlier release groups a name by its run of highest id alone; where it last settled a head that the current listener groups otherwise, the current listener settles it again with the same `check_runs` at a higher `generation`.

- `concluded_runs`, left out where there is none: for each check whose `check_runs` run GitHub concluded `skipped`, the newest older run of that name that concluded otherwise, as `{name, id, conclusion, group}`.
  `group` is the group that run would be in (`passed`, `failed`, `cancelled`, or `skipped` for a `neutral` run).
  A listener of an earlier release sends none.
  Where the listener may not know every older run of such a check's name, after the head's record expired or while an older run of it is unresolved, the head does not settle until a read of the head by Dispatch returns those runs, so such a head can wait longer for its settlement.

- A head publishes only when at least one check has a positive run id.
  A legacy check without one is in the status groups and `failing_checks`, never in `check_runs`.

- `statuses`: each commit status the record holds, as `{context, state, created_at}`.
  Dispatch's CI reconcile records them from GitHub, where its App token holds the Commit statuses permission.
  The listener records GitHub's `status` event, which names no pull request, from Dispatch's App's webhook alone, in each record it holds of a pull request at that commit, unless the event lists one to nine branches that contain the commit and none is at it, so a status whose state changes after the commit settled settles it again; a record made later takes the status then.
  A status alone never makes a head publish.

- `all_statuses`: each context's newest commit status in any state, `pending` included, as `{context, state, created_at, target_url, description, creator_login, creator_id}`.
  `statuses` keeps each context's newest `success`, `failure` or `error` alone: decide the head by it, since a context that stays `pending` holds no head back.
  Each of the two fields is left out where the record holds no such status, and a listener of an earlier release sends no `all_statuses`.

## Order settlements of one commit

Compare the check-run ids of the names both attempt sets share; a name only the incoming set has counts as higher:

1. Some id higher, none lower: newer.

2. Every id equal: the same set.

3. Some id lower, none higher: older, so stale.

4. Higher and lower together: a mixed view.
   Apply it, and decide each name by its newest run.

- Ignore names only the stored set has: a check can vanish from GitHub's view, and a record recreated after the seven-day KV TTL starts sparse.

- Keep a fence: the per-name maximum id over every set you accepted, pruning nothing.
  No timestamp orders check runs.

- At the same set, a higher `generation` is newer and a lower one stale.
  An equal `generation` with the same `snapshot` is a duplicate;
  with a different `snapshot`, drop it as a conflict, since only a recreated record reuses a generation.

- Order two statuses of one context by `created_at`, and keep the later.
  A settlement that is otherwise stale, a duplicate or a conflict still applies a status entry with a later `created_at`, and changes nothing else.

## Apply a live settlement

- A live settlement may be an incomplete view of the head: a webhook was missed, or the record was recreated.
  It decides every name it reports and says nothing about the names it leaves out.

- A known failure among the names it leaves out stands.
  The head is red while any check-run failure remains, or while a status you keep is `failure` or `error`.

- A run GitHub concluded `skipped` ran nothing, so it says nothing of what its check came to.
  Keep, beside the fence, each check's newest run that was not `skipped`: its id and its verdict, from `check_runs` or `concluded_runs`, whichever has the higher id.
  That run decides the check while its newest run is `skipped`, and an older run reported later, in either field, changes nothing.
  A `neutral` run is a verdict its job chose, and decides.
  Keep the skipped run in the fence all the same: a newer settlement is still ordered by the highest id, and GitHub's branch protection takes a skipped required check as passing.

- Keep commit statuses apart from check-run failures, because a status has no check run: a check run with a status's name cannot retire that status.

## Reconcile with GitHub's rollup

- The reference reads no rollup.

- GitHub's read is complete: its failing check runs and failing statuses replace the stored ones wholesale.

- Compare its attempt set in the same way.
  A newer set merges into the fence and takes the identity, with no listener generation;
  the same set applies GitHub's verdict and keeps the listener identity for duplicate detection;
  ignore an older set, a mixed set, and an empty set when the fence already holds ids.

- After a terminal (green or red) read, accept a live settlement at the same set only if its effective outcome agrees with GitHub's verdict:
  the check-run failures it reports, plus the stored ones it leaves out, plus each failed status you keep once its `statuses` merge in.
  One that disagrees is stale, whatever its generation, until the set advances.

- A pending or cancelled-only read takes the green off a green head, leaves a red head red, and ends GitHub's authority at that set; the next terminal live settlement then applies under the usual generation and duplicate rules.

## Known gaps

- A run whose conclusion changes in place, on the same run id: GitHub's view stands until the next successful, non-skipped read at that set.

- A check whose highest run is deleted on GitHub: the fence keeps that id, and only a newer run of that name, or GitHub's read, retires its failure.

- A legacy in-progress check whose completion is never seen holds the head unsettled: rerun that check.

- A consumer that orders head changes by the pull request's `updated_at` (one-second resolution) accepts a stale read of the previous head made in the same second as its replacement, until its next accurate read.
