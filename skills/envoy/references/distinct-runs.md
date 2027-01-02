# Reporting the distinct runs of a check settlement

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
