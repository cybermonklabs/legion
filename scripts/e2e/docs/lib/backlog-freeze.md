# lib/backlog-freeze.sh

The driver of the `v-backlog-freeze` verification, which reads what a person's backlog move stops.
Two real agents write to one issue's shared working copy, one from its architect pane and one detached in a session of its own under the implementer's;
the task's pull request waits in the native merge queue of a protected test repository;
a person moves the issue to backlog from the command line;
and 30 seconds after that move the driver reads both writers, both sessions, the saved-work store and the queue entry.
Its pass says that neither writer appended after the stop limit, that both sessions ended, that no new work was saved and that the queue entry is untouched.

```sh
. "$root/scripts/e2e/lib/backlog-freeze.sh"     # sourced, never run
```

The move counts only while Dispatch records it as a person's write, so the credential that types it must hold the person scope and must not be a pod token;
a write Dispatch records under any other kind ends the run at exit 3, because the driver then has no person-authorized move to measure.

`--no-freeze` names the negative control, whose source is built with the pane writer drain removed.
In that arm the driver reports every judged failure other than the late detached writes at exit 3, so exit 1 from the control always names those writes, with the latest of them and the two queue reads that both found the entry waiting.

`freeze_preflight` refuses a repository whose `main` cannot hold a singleton with the required `gate` check, or that already has an open pull request or a queue entry.
It takes the group wait from the live ruleset, and the run ends at exit 3 when no merge-queue rule names one, because without it nothing bounds how long the entry may wait.
Exit 3 also covers a fixture that merged inside the observation, a foreign entry at any sample of the window, an entry that is gone at the reading whose removal GitHub attributes to anyone but a role App, and a history the driver could not read.
An entry that is still queued but differs from the one GitHub made fails, so a stop that dequeues the entry and submits it again has a failing path.

## What a caller supplies

The file defines the `freeze_*` functions and `run_backlog_freeze`, and reads everything else from the script that sources it.
It calls `fail`, `new_run` and `runner` of [`single-node-acceptance.sh`](../single-node-acceptance.md#single-node-acceptancesh), `until_true` of [`lib/rig.sh`](./rig.md#librigsh), `dispatch_get` of [`lib/workflow.sh`](./workflow.md#libworkflowsh), and `proc_start`, `proc_parent`, `proc_stat_field`, `record_start` and `stop_pid` of [`lib/process-tree.sh`](./process-tree.md#libprocess-treesh).
It also calls `architect_a2_setup`, `architect_a2_operator`, `architect_a2_approve`, `architect_a2_records` and `architect_a2_events`, which the A2 acceptance library holds, and that library is not in this checkout.
Its variables are the rig's: `repo`, `issue`, `work`, `state`, `run_dir`, `evidence`, `dispatch_base`, `rig_postgres_id`, `implement_app_login`, `review_app_login`, `freeze_control` and `freeze_self_move`.
It runs `gh`, `jq`, `docker exec` against the rig's PostgreSQL, and the `legion` binary of the run's kit.

**No scenario in this checkout runs it.**
A run needs the whole single-node deployment and the A2 library above, and `SINGLE_NODE_REPOSITORY=OWNER/REPO` naming a test repository whose `main` carries a merge queue with `grouping_strategy ALLGREEN`, `min_entries_to_merge` above one and a wait of two minutes or more.
`bazel test //scripts/e2e/lib:backlog_freeze_test` covers `freeze_late`, which decides from the two witness copies whether a writer appended after the limit, and refuses an emptied witness rather than reading it as a stop.
