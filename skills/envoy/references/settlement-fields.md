# Pull request check settlement fields

## What a settlement carries

A later settlement can carry `superseded_settlement: "true"`. An exact copy can arrive. Apply the ordering below either way.

| Field | What it carries |
| --- | --- |
| `check_runs` | The attempt set: the latest GitHub check-run ID per check name, sorted by name. An entry without `conclusion` gives no result: take the check's result from `check_run_details`. Each entry is `{name, id, conclusion, app_id}`. |
| `check_run_details` | Every distinct run the listener reports, same-named runs included. See [Report distinct runs](distinct-runs.md). |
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
