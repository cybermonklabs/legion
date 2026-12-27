# Ordering pull request check settlements

Read this when you write or review code that consumes `pr.<n>.checks` settlements and must decide which of several settlements of one commit is current.
The Legion daemon's implementation is the reference: `CompareAttemptSets`, `ClassifySettlement`, `EffectiveOutcome` and `ApplySettlement` in `packages/daemon/internal/classify` of cybermonklabs/legion.

## What a settlement carries

- A commit can settle more than once.
  A later settlement can carry `superseded_settlement: "true"`, and an exact copy can arrive.

- `check_runs`, the attempt set: the latest GitHub check-run id per check name, sorted by name.
  `generation`: the listener record's state version.
  `snapshot`: the record's hash.

- Each `check_runs` entry is `{name, id, conclusion, app_id}`.
  `conclusion` is GitHub's own word for that run (`success`, `skipped`, `neutral`, `timed_out` and the rest, and a word GitHub adds later), absent where the record holds none and from every entry a listener of an earlier release sends.
  `app_id` is the id of the GitHub App that posted the run.
  It is absent where the record names none and from every entry a listener of an earlier release sends.
  These ids and groups order settlements and decide legacy check policy; the run-level report below determines what to tell a worker.
  The `skipped` group names each check whose run GitHub concluded `skipped` or `neutral`; neither proves a pass.
  A `skipped` run ran nothing on the commit, and a `neutral` run ran and proved nothing: read the word to tell them apart.
  A listener of an earlier release puts a `neutral` run in `passed`.

- `concluded_runs`, left out where there is none: for each check whose `check_runs` run GitHub concluded `skipped`, the newest older run of that name that concluded otherwise, as `{name, id, conclusion, group}`.
  `group` is the group that run would be in (`passed`, `failed`, `cancelled`, or `skipped` for a `neutral` run).
  A listener of an earlier release sends none.

- `check_runs_by_app`: the newest run of each check name by each App, as `{name, id, conclusion, app_id}`, sorted by name and then by `app_id`.
  Use this field to judge the runs a base branch's rules pin to specific Apps (`integration_id`).
  Require a passing run from each named App.
  A newer run from another App can hide a named App's run in `check_runs`.
  Use `check_runs` when `check_runs_by_app` is absent.
  A listener omits the field when it would repeat `check_runs`.
  An earlier listener sends none.
  Keep the highest id for each name and App across every settlement, even one that is stale by the attempt set.

- A head publishes only when at least one check has a positive run id.
  A legacy check without one can appear in the status groups, never in `check_runs` or the run-level census.

- `statuses`: each commit status the record holds, as `{context, state, created_at}`.
  The listener records each `success`, `failure` or `error` status that the webhook of its own App (`ENVOY_MERGE_WINDOW_APP_ID`) delivers, on every record it holds of the status's commit; it records no `pending` status and no status of another webhook.
  A status alone never makes a head publish.

## Report distinct runs

Read `check_run_details` before choosing notice wording or counts.
The name-level fields above can hide a failure behind a same-named success.
Each detail identifies one run by `name`, `id`, `status`, `group`, and `disposition` (`current` or `unresolved`).
`conclusion` is GitHub's recorded word, absent when none is recorded.
Use that detail's own conclusion and group, not a name-only lookup.
Recorded metadata includes `app_id`, `check_suite_id`, `url`, `workflow`, `workflow_path`, `workflow_run_id`, `workflow_event`, and `run_attempt`.
`workflow` is the recorded name; `workflow_path` is the file path.
A renderer falls back to the path, then App and suite ids, without inventing a workflow name.

Derive `run_counts` from the complete readable nonempty detail list, even when supplied counts are absent, null, unreadable, or inconsistent.
Count current entries by their result groups and unresolved entries separately.
Unreadable counts do not invalidate readable details.
Absent, empty, null, or unreadable details mean unknown run-level counts and result, even when legacy groups are green or supplied counts are positive.
Only a complete readable nonempty list of successful current entries supports an all-passed claim.
A skipped run ran nothing; a neutral run proved nothing; an unresolved run has ambiguous membership.
List failed, cancelled, and unresolved runs before successful ones within the notice budget, and count omitted runs by outcome.
Keep commit statuses separate from the run census.

Known members of an incomplete newest Actions attempt are current; other recorded runs of that suite are unresolved.
Settlement waits for the newest attempt's completion and complete membership, including copied jobs; a first attempt's membership is complete by GitHub's own run count of its suite.
A run of no recorded attempt that did not start before the newest attempt is unresolved.
Across workflow runs, replacement needs one workflow file and trigger event, whole groups, every replacing start strictly later than every replaced start, and no skipped replacing member.
Missing, equal, or overlapping starts prove no replacement; workflow run ids prove no execution order.
Missing attempt or workflow-source facts can leave runs unresolved.
A record that lost part of its run list settles with every surviving run of every App unresolved, and names none as replaced.
Where any run is unresolved, say that the result is incomplete before you give a count: zero current failures beside unresolved runs is not a pass.
A later settlement at a newer `generation` can keep every detail and change only the name-level fields; store it, and tell nobody again.

A readable settlement can also leave out a run that you hold for the same commit: the listener's record of a commit expires a week after its last write, and one that began again lists only what ran since.
Keep the settlement's runs as it lists them, and keep the held run beside them as unresolved unless the settlement accounts for it.
It accounts for a run in two ways only: `check_run_details` lists the run's id, or `superseded_run_ids` names it as replaced.
The listener alone decides what replaced a run, from facts that a settlement does not carry, so never work a replacement out from names, attempts, workflow files or a mention in `check_runs`.
`superseded_settlement` and a higher run id, workflow run id or generation do not account for a run.
Keep a failed or cancelled check that came with no run id by its name, and call each later readable result of that commit incomplete.

Keep the report separate from the name-level ordering fence and required-check decisions.
Persist its head, generation, snapshot, details, superseded ids, and unknown state through replay into notices.
An accepted newer settlement without readable details makes that version's report unknown: show neither stale details nor an all-passed legacy claim.
Keep the held runs of that commit aside, unshown, and list each one that the next readable settlement does not account for as unresolved.
Never attach one head's report to another head.
Older readers ignore these additive fields; older listeners send no run-level evidence.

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
  A settlement that is otherwise stale, a duplicate or a conflict still applies a status entry with a later `created_at`.
  It does not move the attempt set.
  The per-App run history is separate.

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
