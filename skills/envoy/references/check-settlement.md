# Ordering pull request check settlements

Read this when writing or reviewing a consumer of `pr.<n>.checks` settlements.
For the Legion daemon's check policy, see `CompareAttemptSets`, `ClassifySettlement`, `EffectiveOutcome` and `ApplySettlement` in `packages/daemon/internal/classify`.

## Session checks cards

- Record the latest GitHub `updated_at` that names each commit as the head and the latest `synchronize` that names it as `before`.
  A strictly later replacement hides that commit's wildcard cards.
  Show a wildcard card when both times agree or the commit was never seen.
  Keep the latest settlement hidden for a replaced commit and offer it again if GitHub reinstates that commit.

- At handoff, read the current follows to choose the full or short card.
  Skip a different short result if a strictly later envelope time is confirmed for its commit.
  A displayed or in-flight card confirms its envelope time, as does a settlement that repeats the displayed result and failing names.
  An oversized notice carries the relay send time and neither confirms a settlement time nor supplies a time to compare.
  A refused card leaves the decision open for its next delivery.
  If the host saves receipts, restore the displayed result, failing names and confirmed time from those receipts.

- Deduplicate by event ID across full, short and cut cards.
  An exact `.checks` follow receives every distinct full settlement.

- For a cut settlement, derive the result from run counts, then check groups, then the GitHub headline.
  With no readable result the card says `unknown`.
  A listener notice for an oversized delivery carries the original GitHub subject, event ID and headline when they fit.
  Match an abbreviated SHA only when exactly one known commit has that prefix, including commits named in queued settlements.
  Show the result if the commit is ambiguous or unknown.

- Keep the follows ended by a close through the stream's replay window, including after the listener accepts the unsubscribe.
  An unmerged close can restore those follows when a reopen has the same or a later GitHub update time.
  Compare a Dispatch removal's request time with the original asks in that restoration record, and apply a base opt-out only to the exact base topic.

## What a settlement carries

A later settlement can carry `superseded_settlement: "true"`.

| Field | What it carries |
| --- | --- |
| `check_runs` | The attempt set: the latest GitHub check-run ID per check name, sorted by name. An entry without `conclusion` gives no result: take the check's result from `check_run_details`. Each entry is `{name, id, conclusion, app_id}`. |
| `check_run_details` | Every distinct run the listener reports, same-named runs included. See [Report distinct runs](#report-distinct-runs). |
| `run_counts` | The current runs of `check_run_details` counted by group, and the unresolved ones apart. |
| `superseded_run_ids` | The recorded runs that others replaced. Omitted if there are none. |
| `failing_checks` | The name and URL of each current failed run. |
| `generation` | The listener record's state version. |
| `snapshot` | The record's hash. |
| `concluded_runs` | For each check whose `check_runs` run concluded `skipped`, the newest older run with that name that concluded otherwise, as `{name, id, conclusion, group}`. Omitted if there are none. `group` is the group that older run would be in: `passed`, `failed`, `cancelled`, or `skipped` for a `neutral` run. |
| `check_runs_by_app` | The newest run of each check name by each App, as `{name, id, conclusion, app_id}`, sorted by name and then `app_id`. Omitted if it would repeat `check_runs`. |
| `statuses` | Each commit status the record holds, as `{context, state, created_at}`. The listener records `success`, `failure` and `error` deliveries from the configured GitHub App webhook (`ENVOY_MERGE_WINDOW_APP_ID`) on every record it holds for that commit. It ignores `pending` deliveries and deliveries from other webhooks. |

- **Show the conclusion.** `conclusion` is GitHub's own word (`success`, `skipped`, `neutral`, `timed_out`, or any other word GitHub uses, including a new one).
  Show that word. Order settlements and decide check policy by run IDs and status groups. Tell a worker the result from the distinct runs.
  The `skipped` group contains `skipped` and `neutral` runs, and a check whose newest run has no end on record under its name, where the settlement reports no finished run of its name other than an unresolved pass; none of these proves a pass.
  It also contains a check with a run that has no result although its rerun ended, where no reported run of its name failed or was cancelled.
  Read the word to tell them apart: a `skipped` run ran nothing on the commit, while a `neutral` run ran and proved nothing.
- **Read App identity.** `app_id` is the ID of the GitHub App that posted the run.
  An entry omits `conclusion` or `app_id` when the record holds no value for that field.
  A `check_runs` entry also omits a passing `conclusion` while another run of its name has no result although its rerun ended; `check_run_details` has both runs.
  Earlier listeners omit each field from every entry.
- **Check App-pinned rules.** Use `check_runs_by_app` for checks the base branch's rules pin to Apps (`integration_id`), and require a passing run from each named App.
  A newer run from another App can hide a named App's run in `check_runs`.
  Where a rerun ended and left a job without a result, `check_runs_by_app` can still show another run's pass of that name: read `check_run_details` before you take it.
  Use `check_runs` when `check_runs_by_app` is absent. A run that does not identify the named App does not prove an App-pinned pass.
  Keep the highest ID for each name and App across every settlement, even one stale by the attempt set.
- **Know when a head publishes.** At least one check must have a positive run ID; a status alone never causes publication.
  A legacy check without a positive run ID appears in its status group, and in `failing_checks` if it failed. It is absent from `check_runs` and `check_run_details`, and the run-level result is then unknown.
  Where the listener's own run list is incomplete, the other runs are listed as unresolved instead and `failing_checks` is empty.
- **Read unfinished runs.** `check_runs` and `check_runs_by_app` carry no `status`, since a settlement goes out only when nothing runs.
  `check_run_details` has the status of a job whose rerun ended without its result, and `superseded_run_ids` names a run that another run replaced.
  A settlement of an earlier listener can give an entry GitHub's word for a run that has not completed, such as `queued` or `in_progress`.
  An entry without `status` supplies no evidence that another check is running.
- **Read commit statuses.** `statuses` carries `{context, state, created_at}`.
  The listener records `success`, `failure` and `error` from its own App (`ENVOY_MERGE_WINDOW_APP_ID`) on each record of the status's commit.
  It ignores pending statuses and statuses from other Apps. The event-fed view can carry pending statuses.

## Report distinct runs

`check_runs` and the status groups hold one run per name, so a failure can hide behind a same-named success.
Read `check_run_details` before you choose the words or counts of a notice.
For a cut settlement card, read `check_run_details` in the whole card, as "Read a cut delivery whole" in `skill://envoy` says.

1. **Read each entry by its `id`.** Each entry has `name`, `id`, `status`, `group` and `disposition` (`current` or `unresolved`).
   Use that entry's own `conclusion` and `group`, never those of another run with its name. `conclusion` is absent when the record holds none.
   The other fields identify the run where they are recorded: `app_id`, `check_suite_id`, `url`, `workflow`, `workflow_path`, `workflow_run_id`, `workflow_event` and `run_attempt`.
   To name the workflow, use `workflow`, then `workflow_path`, then the App and suite IDs.
2. **Count from the entries.** Count `current` runs by `group` and `unresolved` runs apart. Do not trust `run_counts` over readable entries, and keep the entries if `run_counts` is absent or unreadable.
3. **Say what the entries prove.**

   | `check_run_details` | Result |
   | --- | --- |
   | Absent, null, empty or unreadable | Unknown, even if every status group is green. |
   | Any `unresolved` entry | Incomplete. Say so before any count. No current failure is not a pass. |
   | Only `current` entries, all `passed` | All passed. |
   | Any other readable list | The counts, with failed and cancelled runs first. A `skipped` or `neutral` run is no pass. |

   The short card that a pull request follow shows reads the same entries, but says `result: passed` when no entry is unresolved, no current run failed, was cancelled, is running or is queued, and at least one current run passed.
   It counts valid `check_run_details` entries, using `run_counts` or the older count fields when the details are missing or invalid.
   For cut deliveries, use the summary sources listed under [Session checks cards](#session-checks-cards).
   Follow the `.checks` topic by its own name to get the entries and apply this table.

4. **Keep a held run until the settlement accounts for it.** The listener's record of a commit expires a week after its last write, and a new one can leave out earlier runs.
   A run you hold for the commit is accounted for if `check_run_details` lists its ID or `superseded_run_ids` names it.
   Report any other held run beside the settlement's runs as unresolved.
   Do not work out a replacement from names, attempts, workflow files, higher IDs, `check_runs` or `superseded_settlement`. The listener decides it from facts the settlement does not carry.
   Keep a failed or cancelled check that has no run ID by its name, and call each later result of that commit incomplete.
5. **Store the report apart from the fence below.** Store its head, `generation`, `snapshot`, entries, replaced IDs and whether it is unknown.
   A newer accepted settlement without readable entries makes the result unknown: show neither the older entries nor an all-passed claim.
   Keep the held runs aside for the next readable settlement. Never use one head's report for another head.
   If a newer `generation` changes only name-level fields, store it and send no notice.

A `current` entry in the `running` or `queued` group is a job whose rerun has ended without its result reaching the listener.
Say that its result is missing; a later settlement gives it if the listener gets it.
An entry is `unresolved` when the record cannot show whether another run replaced it.
The listener publishes a rerun only after its own end is recorded and GitHub's run count for its suite is met, and a job that the rerun kept counts only once Dispatch has read its attempt from GitHub.
A check run that a workflow posted through the API belongs to no attempt: a rerun does not replace it, a newer posted run of its name in the same suite does.
A renamed run counts under its last name.
Where GitHub's times do not show which name is the last, the run replaces nothing.
A posted run or a run of another App is then replaced only by newer runs under each name that can be the last, of the same App and, for a posted run, in the same suite.
A job is then replaced by a rerun of its own workflow run, or once the jobs of each name that can be the last are replaced by those of another workflow run.
Where a write by an earlier listener erased a renamed run's new name, an older failure can be named as replaced until a full listing from GitHub brings that name back.
A posted run with no recorded suite replaces nothing and is not replaced.
A GitHub Actions run with no recorded link or attempt is `unresolved`, since it can be a job or a posted run: `failing_checks` does not name it when it failed, but its entry has the group `failed`.
A later result of a run that has no completion time is not recorded over a result of that run that has one.
Across workflow runs, the runs of one check name replace those of another workflow run only with the same workflow file and event, when that workflow run's newest attempt started later, every replacing run started later than every replaced one, none was skipped or neutral, the record shows no attempt of either workflow run that it does not know, and the last name of at least one replacing job is known.
Earlier listeners send none of these fields, and earlier readers ignore them.

## Order settlements for the daemon's check policy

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
