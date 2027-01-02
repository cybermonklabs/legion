# lib/delivery-record.ts

Writes a run on a local stack as the legion-delivery record: the file that the staging check `legion-delivery` of agent-infra keeps for each run, so that one reader judges a staging run and a local run alike.
A local case drives its issues on a one-node stack (the live rig of `lib/live-rig.sh`, or `single-node-acceptance.sh`), names each issue and each of its own steps to this exporter as it goes, and asks for the record at its end, while Dispatch still answers.

```sh
bun scripts/e2e/lib/delivery-record.ts init --state DIR --dispatch URL --header-file FILE --scenario NAME --main NAME --person ID \
  [--daemon-log FILE] [--store-dsn-file FILE] [--run-mark DIR] [--legion FILE] [--omp FILE] \
  [--git DIR | --github-repo OWNER/REPO] [--legion-checkout DIR --legion-pr N ...] [--suffix WORD]
bun scripts/e2e/lib/delivery-record.ts issue --state DIR --name NAME --key KEY
bun scripts/e2e/lib/delivery-record.ts move --state DIR --move JSON
bun scripts/e2e/lib/delivery-record.ts record --state DIR --out FILE
```

`init` keeps the run's settings in `DIR/config.json` and refuses a directory that already holds them.
The header file holds the `Name: value` lines sent with each read of Dispatch, such as the rig person's `X-Dispatch-User`; the config names the file and holds none of its values.
`issue` names an issue of the run once Dispatch has filed it; a name takes one key.
`move` keeps one step the harness made, a JSON object with a `name` of lowercase letters, digits and dashes that no earlier step of the run took, and any other fields the case's readers read (`request`, `status`, `response`, `person`, `issue`, `event`).
To the step it adds its place among the steps (`move`), `made_at` unless the step gives one, every named issue's workflow (`workflows`), the sessions Dispatch reads live among the open launches (`live`), and a read of the run's processes (`processes`); it reads the daemon's store of launches too.
`record` writes the record to FILE.
A command given wrong input exits 2 with its usage, and one whose read or write fails exits 1.

The record holds:

- `scenario`, `local: true`, and `workflow_read_at`, when the main issue's workflow was read;
- `issues`, by name: `key`, `project`, `issue` (`GET /api/v2/issues/{key}`), `workflow` (`GET /api/v2/issues/{key}/workflow`) and `events` (every page of `GET /api/v1/issues/{key}/events`, oldest first);
- `workflow` and `events` of the main issue again, as the staging check keeps them;
- `log`: every event of `GET /api/v2/events` from the first issue's `issue.created` on whose `issue_key`, or payload's `issue`, is a key of the run;
- `moves`: the steps `move` kept, in order;
- `origin`, the origin of Dispatch, and `expect`: `{person, origin}` as `init` named them;
- `release`: the revision and version that `legion version` of `--legion` prints, `selected.omp`, the build that `--omp --version` prints after `omp/`, and `legion`: for each `--legion-pr`, whether the daemon's revision holds the pull request's merge commit, or its head while it is open, by `git merge-base --is-ancestor` in `--legion-checkout`;
- `pods`: `{error}`, since a local stack runs no pod;
- `daemon`: `{deployment_uid: null, pods: [], log, error}`, where `log` holds each line of `--daemon-log` that names a key of the run or a session of its launches;
- `processes`: one read at each step and one at the end, each `{read_at, at, host, pod: null, uid: null, container: null, items}`, where `items` are the processes that carry the run's mark (`LEGION_E2E_RUN` equal to `--run-mark`) and either run Oh My Pi (`omp` or `omp.real`) or carry `LEGION_ROLE` or `LEGION_ISSUE`, each as the staging check's process read gives it: `pid`, `ppid`, `start` (UTC, to the second), `args` (joined, at most 600 characters), `issue`, `role`, `session` (`DISPATCH_SESSION_ID`, else the value of `--session-id` or `--resume`) and, for Oh My Pi, `omp_version`, the build its executable prints after `omp/`, or `omp_error`;
- `store.launches`: the rows of the daemon's `task_agent_launches` for the run's issues, without the claim token, the process locator and the prepared brief and pod, each with `first_seen` and `last_seen`, the first and last read that held it;
- `git.commits`: for each report commit, pull request head and merge commit of the workflows, `{read_at, issue, parents, changed: [{status, path}]}`, from `--git` or from GitHub through `gh api` with `--github-repo`;
- `suffix`, when `init` named one.

A field the run cannot fill holds an `error` string, and the record is still written.
