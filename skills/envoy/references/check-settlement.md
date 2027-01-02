# Ordering pull request check settlements

Read this when you write or review code that decides which `pr.<n>.checks` settlement of one commit is current.
Use the Legion daemon's implementation as the reference: `CompareAttemptSets`, `ClassifySettlement`, `EffectiveOutcome` and `ApplySettlement` in `packages/daemon/internal/classify` of cybermonklabs/legion.

## What a settlement carries

Read `skill://envoy/references/settlement-fields.md` for the fields of a settlement and how to read them.

## Report distinct runs

Read `skill://envoy/references/distinct-runs.md` before you choose the words or counts of a notice.

## Order settlements of one commit

1. **Compare attempts by run ID.** Compare the names both sets share. An incoming-only name counts as higher.
   Ignore a stored-only name: a check can vanish from GitHub's view, and a key-value record recreated after its seven-day time to live starts sparse.

   | Comparison | Result |
   | --- | --- |
   | Some ID higher, none lower | Newer. |
   | Every ID equal | Same set. |
   | Some ID lower, none higher | Older, so stale. |
   | Higher and lower together | Mixed. Apply it and decide each name by its newest run. |

2. **Keep the fence.** Retain the per-name maximum ID over every accepted set; prune nothing.
   Order check runs by ID, not by timestamp.
   An accepted settlement can update a run's conclusion at the same ID without advancing the fence.
3. **Break a same-set tie by `generation`, then `snapshot`.** Higher `generation` is newer; lower is stale.
   At equal `generation`, an identical `snapshot` is a duplicate.
   Drop a different `snapshot` as a conflict: only a recreated record reuses a generation.
4. **Order statuses separately.** For each context, keep the status with the later `created_at`.
   If times match, the daemon uses the incoming status only when it accepts the whole settlement.
   Apply a later status even from a stale, duplicate or conflicting settlement. It does not move the attempt set.

## Apply a live settlement

1. **Apply every reported name.** A live settlement may be incomplete because a webhook was missed or the record was recreated.
   Leave omitted names unchanged; a known failure on an omitted name still stands.
2. **Keep each check's newest non-`skipped` run beside the fence.** Keep its ID and verdict, using the higher ID among the check's non-`skipped` entries in `check_runs` and `concluded_runs`.
   Use that verdict while the newest run is `skipped`. A skipped run supplies no verdict of its own.
   If there is no older verdict, the daemon uses the reported failures and cancellations and keeps those for omitted names.
   A run with an ID lower than the stored non-`skipped` verdict's ID does not change that verdict.
   A `neutral` run can replace an older verdict because the job ran. It does not prove a pass.
   Keep the skipped run in the fence: the highest ID still orders settlements, and GitHub's branch protection accepts a skipped required check as passing.
3. **Keep commit statuses apart from check-run failures.** A status has no check run. A check run with the same name cannot retire the status.
   The head stays red while any check-run failure remains or a retained status is `failure` or `error`.

## Reconcile with GitHub's rollup

Use this section if your consumer reads GitHub's rollup. The Legion daemon does not read it.

1. **Compare GitHub's attempt set the same way.** Ignore older and mixed sets. Ignore an empty set if the fence already holds IDs.
   Merge a newer set of run IDs into the fence. Make it the current set without assigning a listener `generation`.
   At the same set, apply GitHub's verdict and keep the listener identity for duplicate detection.
2. **Replace the failures for an accepted read.** Replace the stored check-run failures and status failures with the failures GitHub reports.
3. **After a terminal (green or red) read, compare effective outcomes at the same set.** Accept a live settlement at that set only if its effective outcome agrees with GitHub's verdict.
   Compute the outcome from the check-run failures it reports, the stored check-run failures it omits, and the failed statuses kept after merging its `statuses`.
   Treat disagreement as stale regardless of `generation`, until the set advances.
4. **After a pending or cancelled-only read, clear a passing verdict and keep a failing verdict.** The read ends GitHub's authority at that set.
   Apply the next terminal live settlement under the usual generation and duplicate rules.

## Known gaps

| Case | Limit or action |
| --- | --- |
| A legacy in-progress check's completion is never seen. | The head stays unsettled. Rerun the check. |
| A consumer orders head changes by the pull request's `updated_at` (one-second resolution). | It accepts a stale read of the previous head made in the same second as its replacement, until its next accurate read. |
