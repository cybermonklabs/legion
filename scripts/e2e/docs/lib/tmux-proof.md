# lib/tmux-proof.sh

The run a live proof on tmux makes around its own scenario, which [`multi-task-release.sh`](../multi-task-release.md#multi-task-releasesh) uses:
the checks of its prerequisites and its rig, the stand-in for GitHub's webhook delivery, the airlock guard, the person's issues, the reads a check judges, the runner of each check and the verdict.

```sh
. "$(dirname "$0")/lib/tmux-deployment.sh"     # first thing, then drop_role_environment
# … the proof's own settings …
. "$root/scripts/e2e/lib/tmux-proof.sh"        # sourced, never run
# … write_instructions and the proof's checks …
proof_prerequisites
proof_rig
# … the person's issues and `scenario NAME [NEED…] -- FUNCTION` calls …
proof_verdict
```

Sourcing it defines functions, sets the rig's variables empty, sources the libraries the rig runs on ([`lib/rig.sh`](./rig.md#librigsh), [`lib/workflow.sh`](./workflow.md#libworkflowsh) and the others it names at its top) and sets the run's traps: `cleanup` on `EXIT`, and the `ERR`, `HUP`, `INT` and `TERM` traps.
It checks and starts nothing until the proof calls `proof_prerequisites` and `proof_rig`.
Each proof keeps its own instructions (`write_instructions`), which `proof_rig` calls, and its own checks.
The daemon's `legion.yaml` (`write_legion_config`, which `write_legion_yaml` writes: the design gate off, an admission cap of 6, and on the proxy route `review_on_github: comment` for the project, since there both roles act as the implement App and GitHub refuses that App's approval of its own pull request) and the pane's agent the endpoint watcher reads (`agent_descendant`) are this file's, since every agent of the multi-task proof is an Oh My Pi pane.
On the proxy route `write_legion_config` asks the release under test, with its own `legion config check` (bounded to 60 s), whether it takes that key.
A release from #9843 until #13801, such as c53f728e, refuses it with `legion config check: projects[N].review_on_github: comment is refused by this release: …`; only on that line does the project run without the key, with a note that quotes the reason, and such a release also refuses the run's task-form plans, so no review of its plans comes to GitHub.
Any other answer of the check leaves the key in place.

Each item below names a function, then what it does.

- `proof_prerequisites`, `proof_rig`, `start_proof_dispatch`, `read_proxy_transport`

  check the model route, the release tree the proof's `release_variable` names, the tools (`openssl` among them), the Bun that Dispatch's GitHub adapter and the GitHub relay start on (the Bun release this checkout's `.bun-version` pins, [`pinned_bun`](./rig.md#librigsh)), the GitHub route, `LEGION_E2E_PROXY_TRANSPORT` (`read_proxy_transport`) and the proof human, and then build the release's binaries (Dispatch with `-tags testhooks`, as in Bazel's test server) and start the rig:
  Postgres and NATS with the operator-managed buckets (`proof_fixture_buckets`), the listener (`start_proof_listener`), Dispatch's GitHub adapter (`start_dispatch_github`), Dispatch with the run's throwaway App, the project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS` and `DISPATCH_CREATE_HELD_PLAN_FIELDS=on` (`start_proof_dispatch`), the project and its default repository, the Oh My Pi profile with the release's own plugins, the proof's instructions and daemon, the endpoint watcher, the GitHub relay (`start_proof_relay`) and, on the proxy route, the airlock guard.
  `LEGION_E2E_PROXY_TRANSPORT` is `airlock` (the default) or `release`; `release` is for a build-service pod whose `agent-secrets` releases installation tokens and which reaches GitHub with no HTTPS proxy, and it needs the proxy route

- `proof_fixture_buckets`, `start_proof_listener`

  provision the operator-managed buckets with the release's `fixturebuckets`, with `-private-projects`, the empty private-projects bucket that Dispatch fills, where that `fixturebuckets` has the flag, and with `-ci-evidence`, the CI copy and receipt streams Dispatch's CI intake reads, where it has that flag; the listener then starts with `ENVOY_GITHUB_CI_COPIES=on`, so each CI delivery of the relay reaches Dispatch's CI record.
  A release whose `fixturebuckets` lacks one of those flags runs without what the flag makes, with a note, and without `-ci-evidence` the listener starts without the setting

- `start_dispatch_github`

  makes a throwaway RSA key for Dispatch's GitHub App and starts [`lib/single-node-dispatch-github.ts`](./single-node-dispatch-github.md#libsingle-node-dispatch-githubts) with its public half, and `start_proof_dispatch` points Dispatch's `DISPATCH_GITHUB_API_BASE` at it.
  Without an App key Dispatch's delivery intake stays idle, so it records no pull request the relay delivers, and each implementer's report stays pending with `RUN_REPORT_PULL_IDENTITY_UNAVAILABLE`.
  The adapter reads the repository as the implement App: on the proxy route with the `airlock` transport through the airlock proxy under `GITHUB_READ`, and otherwise with the implement App's read release (`LEGION_IMPLEMENT_APP_READ`)

- `start_proof_relay`

  starts [`lib/github-relay.ts`](./github-relay.md#libgithub-relayts) as the proof human, for the run's own pull requests (head branch `legion/<project>-…`): it posts their `pull_request`, `check_run`, `workflow_run` and `check_suite` deliveries to the run's listener, signed with the run's webhook secret, and writes each to `relay.jsonl` in the evidence.
  A relay that stops writes its exit and its last line to `pane-endpoint-violation.txt`, which ends the run at the next poll of any check

- `guard_airlock_grant` and `retire_airlock_guard`, of [`lib/airlock.sh`](./airlock.md#libairlocksh)

  on the proxy route `proof_rig` starts the airlock guard once the daemon serves, with the daemon's grant end: it ends the daemon and its tmux server five minutes before that end, or at the first airlock refusal in the daemon's log; the teardown ends the guard before it stops the daemon

- `dispatch_events`, `status_changes`, `daemon_actor`, `runs_of`, `worker_began`, `plan_workflow`, `plan_tasks`, `document_blocks`, `merges_of`, `task_pull`, `plan_refusal`, `plan_refusals`, `compare_holds`, `pull`, `architect_sessions`, `architect_ready`, `issue_done`

  the reads a check judges: Dispatch's event log of an issue, its status changes, a task's runs, when a run's worker began (`worker_began RUN`: the run with `began` added, the later of its `started_at`, which for a plan in task form is the time Dispatch granted the task, and the earliest header time of the Oh My Pi session files `$profile_agent/sessions/<folder>/<time>_<session>.jsonl` of its session; it fails, naming why, where no such file holds a session header, which is the file's first line, or its second after the title slot Oh My Pi writes there), Dispatch's workflow read of an issue (`plan_workflow ISSUE`: the answer of `GET /api/v2/issues/{key}/workflow`, or `{"plan":null,"workflow_read":"absent"}` where that read answers 404 for an issue that `GET /api/v2/issues/{key}` finds, as at a release before #13801, which serves no such read; any other answer fails, naming it), the tasks of the plan in force (`plan_tasks STEPS WORKFLOW`: the rows of a steps read, other than generated `generated/<role>/<generation>/<block_id>` rows, that carry the document of the plan Dispatch's workflow read `GET /api/v2/issues/{key}/workflow` has in force; their tasks must be that plan's tasks exactly, once each, else it fails; `[]` while the workflow read has no plan document in force, as with no plan or with the default steps, whose plan has no `artifact_id`, and it fails where the steps read then gives a task a document), the blocks of each plan document a steps read names (`document_blocks`, from `GET /api/v1/artifacts/{id}/versions/{v}?blocks=true&task-identities=true`), the merge runs that passed, each mapped through those blocks to the plan task it merges (`merges_of`, which keeps the raw task key where no block maps it), a task's pull request in the run's repository from Dispatch's steps (`task_pull`: its passed merge run's, else its newest step's), the architect's refusal of a plan, GitHub's compare and pull request (each read may take [`lib/workflow.sh`](./workflow.md#libworkflowsh)'s `gh_seconds`, 120 s), and the sessions of an issue's architect

- `scenario NAME [NEED…] -- FUNCTION`, `keep CHECK NAME`, `fact NAME [VALUE]`, `rest`, `every_launch_endpoint_checked`

  run one check in a subshell of its own and print `ok NAME`, its `FAIL` line, or `UNKNOWN NAME` where a check it needs did not pass;
  keep a read in the check's evidence directory, a fact a later check reads, and the 5 s rest a wait's predicate takes between polls

- `proof_verdict`

  writes each check's outcome to `outcomes.txt` and prints the run's last line, `<proof_name> e2e: PASS` or `<proof_name> e2e: FAIL (<check>:<outcome> …)`, and exits 1 unless every check passed

- `cleanup`

  the `EXIT` trap: it stops every process of the run, sweeps the run's marked processes, copies the transcripts, and, once the proof has written `issues.txt`, closes the run's open pull requests and deletes every branch of the run's project on the repository.
  Each of those GitHub calls may take `gh_seconds`, and the trap prints each one that fails with what `gh` said, a branch list it could not read included.
