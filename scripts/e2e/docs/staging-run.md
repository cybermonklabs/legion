# staging-run.ts

The runner creates one staging issue, hands it to the real daemon, captures the native records, and cleans up the resources that belong to that issue.
It does not score agent behavior or simulate approvals, checks, or completions.
A case drives those changes through the application and GitHub between runner commands.

Set `STAGING_RUN_DISPATCH_URL`, `STAGING_RUN_PROJECT`, `STAGING_RUN_REPOSITORY`, and `STAGING_RUN_BROKER_URL` to the approved staging target and run with the staging pod's identity.
Repository operations use the pod's configured GitHub identity.
For a scratch rehearsal, set `STAGING_RUN_TARGET=scratch`, use explicit loopback HTTP origins for Dispatch and `STAGING_RUN_GITHUB_URL`, and supply the scratch Dispatch CLI's token as `STAGING_RUN_SCRATCH_TOKEN`.
For a single-node run, set `STAGING_RUN_TARGET=single-node`: Dispatch is the rig's loopback origin and `STAGING_RUN_SCRATCH_TOKEN` its CLI token, as in a scratch run, and the repository is the real test repository, read and cleaned up through `gh`, as in staging.
A single-node `create` refuses a project under which the repository already holds a branch (`legion/PROJECT-…`) or a pull request from one, or whose branches or pull requests it cannot list whole, so its cleanup can never close or delete another run's objects; a child issue (`--parent`) takes its parent's project.
[`single-node-acceptance.sh`](single-node-acceptance.md) drives its issues this way.
The runner never defaults to the operator's Dispatch or repository.
The Dispatch CLI it runs takes none of the operator's Dispatch tokens, broker routes or token files (`DISPATCH_TOKEN*`, `DISPATCH_BROKER_*`, `DISPATCH_RESULTS_TOKEN`, `AGENT_SECRETS_URL` but a staging run's own), and `gh` and the reader commands take no `STAGING_RUN_SCRATCH_TOKEN`.

Call each command as `bun scripts/e2e/staging-run.ts COMMAND --run-dir DIR`.
Use a different private directory for each issue; `create` refuses to reuse an existing directory.

- `create --case LABEL --spec-file FILE [--plan-file FILE] [--verification-file FILE] [--parent ISSUE]`
  creates an unadmitted issue and writes its key and bound target to `manifest.json`.
  A parent must be another runner issue in the same project and repository.
  `{{ISSUE}}` in the plan or verification document becomes the new issue key.
  If Dispatch's Markdown round trip would change an attachment, the runner names the refused attachment and summarizes the change without printing the document.

- `start` adds the Legion label and sets the issue to `todo`.
  The architect registers the plan through its own tool.

- `track-branch --name BRANCH` records a branch the run's issue owns: `legion/ISSUE`, `legion/ISSUE.task`, a later give of a task's name (`legion/ISSUE.task.N`, N from 2), or any of those with its `.join` branch, as the daemon names them.
  Use this before opening a pull request.

- `track-pr --number N` records a pull request whose head and base repositories match the run and whose branch belongs to its issue.

- `watch` accepts exactly one of `--until STATUS`, `--until-role ROLE`, `--until-event TYPE`, or `--until-plan`.
  `--timeout SECONDS` sets the limit (default 600).
  Event watches accept `--after-seq N`.
  Dispatch refuses an `N` above the number of the issue's last event.
  Role watches accept `--session ID`; `--completed` requires a passed step.
  `--commit SHA`, `--fix-check ID`, and `--after-capture LABEL` select an ended step, excluding IDs in the named capture.
  `--until-plan` waits for the daemon's selected immutable version, not a draft upload.

- `capture --label LABEL [--session ID ...]` writes `snapshots/LABEL/` and prints its index.
  Use a new label for each capture.

- `cleanup` requires a capture, or `--abort` for an incomplete run.
  It preserves daemon-written `done`; otherwise it moves the owned issue to backlog to stop it.
  For admitted staging issues, `STAGING_RUN_STOP_COMMAND` is an absolute executable called with `--issue KEY --expected-sequence N`.
  It must use an authorized operator or the issue's authorized architect and verify that the daemon accepted the move before returning.
  The daemon writes no status back, so a write Dispatch accepts stands; a write Dispatch refuses is not a stop.
  It discovers pull requests from native step attribution and the issue's branch family.
  It closes owned open pull requests and deletes only owned branches, the family `track-branch` names, the daemon's join branches among them.
  It does not delete Dispatch issues or touch the default branch.
  It writes `cleanup.json`.

The capture index lists saved files and errors by name.
The run's branches and pull requests are discovered whole or not at all: a read that fails leaves the manifest as it was, records the error under `inventory.json`, and writes no `prs.json`, so a judge never takes part of the run's pull requests for the whole.
`issue.json`, `events.json`, `steps.json`, `role-holders.json`, `issues.json`, `daemon.json`, `results.json`, `results.txt`, `handoffs.json`, and `handoff-bodies/` retain the actual Dispatch responses.
`events.json`, `handoffs.json`, each `sessions/ID-messages.json`, and the `checks` of `results.json` hold the rows of every page that Dispatch answered, without the page's own fields.
`issues.json` is the first page, of at most 250, of the project's open issues; its `total` says how many there are.
`steps.json` keeps each role's actual start and end times; for a child run, pod identity must also come from the staging receipt reader.
The selected version's native blocks are in `plan-version.json` when the daemon recorded a selected plan; `plan-blocks.txt` is only the current document view.
`prs.json`, `pr-N-reviews.json`, `pr-N-checks.json`, and `pushes.json` capture the tracked GitHub records.
Single-node captures also keep `repository.json` and `default-branch-rules.json` so a judge can identify each pull request's required checks at the captured head.

When supplied, `STAGING_RUN_TRANSCRIPT_READER` names an absolute executable that reads one authenticated session as JSON given `--session ID`.
This is the evidence reader supplied by staging, including subagent records when that reader holds them.
For a guidance case, return `{entries: [...], composed_prompt: "..."}` with the raw Oh My Pi entries and the composed prompt of that session.
The runner writes its checked-scope output to `sessions/ID.json`; `sessions/ID-messages.json` separately holds Dispatch-targeted messages and is not a substitute for the transcript.
When configured, `STAGING_RUN_CONTROLLER_READER` names an absolute executable the runner calls with `--issue KEY --label LABEL`.
Its JSON goes to `controller-receipts.json` without normalization; this allows staging to supply pod identity, raw daemon tick, outbox, and Envoy holder receipts together.
The corresponding transcript read must retain original agent events, including `agent_end`; the runner does not infer them from step timing.
Each reader emits exactly one JSON object.
The runner validates it and writes the original text, preserving large integer IDs and native event formatting.
A missing reader, unavailable transcript or refused read is recorded as missing evidence.
In staging, `capture` fails if the controller receipt or any explicitly requested transcript is missing, but it still writes `index.json`.
An incomplete staging capture does not permit `cleanup` without `--abort`.
Keep these records private; attach only reviewed excerpts to shared work records.

## Capture a required review hold and release

For the existing review fixture, set `STAGING_RUN_TARGET=staging`, `STAGING_RUN_CASE=review-wait`, `STAGING_RUN_BASE_BRANCH`, `STAGING_RUN_REPOSITORY_ID`, and `STAGING_RUN_RULESET_ID` with the ordinary staging settings.
`create --case review-wait` takes the Plan and Verification files and checks the exact stored version 1 of each.
`start` reads both versions and the effective rules again before admission.
Use `track-pr --number N` for the one fixture pull request that belongs to the issue.

Set `STAGING_RUN_REVIEW_IDENTITY_READER` to an authorized absolute executable.
It receives `--issue`, `--repository`, `--repository-id`, `--base` and `--ruleset-id`.
For a tracked pull it also receives `--number`, `--pull-id` and `--head`.
It returns one JSON object containing `implementer` and `reviewer`, each with `viewer: {login, id}` and its effective `grant` on that repository ID.
The grant supplies `pull_requests: "write"` for each actor, `contents: "write"` for the implementer and the reviewer's `repository_permission`.
For each App actor, also supply `app: {id, slug}` and `installation: {id, app_id, repository_id, suspended_at}`.
Read the identities under their actual credentials and the installation and grants from the authorized staging source.

Use `capture --label before-review --session ID` to pin the pull request, head, merger launch and open wait.
Use `qualify-review` to read the current principals and exact pull head again before the existing authorized reviewer approves it.
Use `capture --label end --session ID` with that same merger session.
Both captures keep the effective branch rules, ruleset, GitHub review decision, checks and reviews, issue comments and workflow.
The controller and transcript readers provide the delivery and resumed-turn observations described in [Forward defect and return proof](forward-judge.md).
An unavailable credential, grant, rule or receipt leaves the capture incomplete.

## Check a stop and resume capture

Run the offline verifier on evidence from the authorized disposable project.

```sh
bun scripts/e2e/lib/staging-stop-resume-evidence.ts subject.json evidence.json
```

Use the `StopResumeSubject` and `StopResumeEvidence` input shapes in [the verifier](../lib/staging-stop-resume-evidence.ts).
Prepare `subject.json` independently of the observations.
Verify the Dispatch, daemon and worker signatures, then record the signed source commits and image digests, the authorized Deployment UID, and the enrolled identities.
Keep the original records with the capture so the operator can check their authentication and provenance.

- Before the run, use the signed daemon's source to confirm the expected refusal for the former `POST /legion/v1/tasks/stop` operation on the fixture issue and task.
  Enter the expected HTTP status (404, 405 or 410) and either the exact structured error code or the exact plain-text body in `expectedRetiredStop`.
  Capture the request and response from the authorized former caller and the original serving daemon Pod, redacting the grant credential.
  A refusal from a proxy, an authentication failure or a response for another operation provides no retirement evidence.

- Record each issue's baseline sequence before the run.
  Keep each authenticated `GET /api/v1/issues/{key}/events` request and original HTTP status and array body.
  Record `readAt` when the response arrives.
  Start paging at the baseline, retain the two query parameters `after` and `limit`, and include the first response shorter than its limit.
  Use `limit=1` while approaching a workflow read that needs the next event, so a later event cannot delay capture of the earlier revision.
  Take the raw `GET /api/v2/issues/{key}/workflow` snapshot after the version 1 page containing its `revision` has arrived, then record the snapshot time.
  If another revision appears in the workflow response, capture that event and read the workflow again within the same phase.

- For both original launches, match the launcher child, process identifier and `/proc` start ticks to the attempt, launch number, binding, generation and Pod UID.
  Take the last live reading after the version 1 page containing Backlog arrives and while the same process still runs.
  For the quiet launch, take activity readings from the same source stream at the start, before Backlog and at that last live reading.
  The stream must increment a monotonic sequence on each turn or activity transition, including the start and end of short background jobs and subagents.
  Use a stream identity that changes on a counter reset and keep all capture times on comparable clocks.
  Preserve the source's coverage evidence for the full interval of more than 30 minutes.
  Two idle readings, a last-activity timestamp or an unchanged count of running jobs cannot establish that coverage.

- Keep the original launcher stop request and reply on the identified connection.
  Timestamp the `launcher_state.lastExit` record for that generation as the launcher reports it, and retain the separate process read.
  For a scope-proof stop, capture `scopeEnded: true` in both the reply and `lastExit`.
  Join the timestamped exit or scope-end observation to the same native launch row's `ended_at` or `scope_ended_at`, respectively.
  The exit observation must occur by the recorded durable end timestamp and before the restart.

- Keep the complete launcher and daemon start history and the inventory of running processes at each launch census, including starts before Dispatch binds a session.
  Record both native workflow and process inventory for the two pause candidates during the pause.
  Account for each workflow launch with its observed process start or the matching daemon reservation with no session, process generation or process locator.
  Use empty lists only when the relevant source was read and had no records.
  Keep the selected plan version and its author, the implementation publication, the next launch's instructions and model, and the original answer, delivery and consumption records for the parked issues.

- Keep the restart, pause and resume receipts with the operator, project, Deployment UID and serving Pod UID.
  Keep the daemon's answer to the pause and to the resume request: the HTTP status and the `pause` it started or ended, and `released` for the resume.
  Save the Kubernetes Pod and ReplicaSet JSON for both daemon Pods while the objects are available.
  Use the Pod's controlling `ownerReferences` entry to find its ReplicaSet, then record the ReplicaSet's controlling reference to the authorized Deployment.
  Preserve the names, namespace and UIDs as returned by Kubernetes.

The verifier checks the records against one another and prints the issue and both status event sequences.
The generic controller and transcript captures do not promise a complete activity stream, a process-start census or timestamps for launcher exit records.
Confirm those sources on the signed release before using this check for staging qualification.

## Rebuild a protected reader

Run the bundle verifier from a pristine checkout of the reviewed source commit, outside the reader Job:

```sh
bash /path/to/staging-reader-bundle.sh COMMIT BUN_REVISION ENTRYPOINT SHA256 NEW_OUTPUT
```

Use the full source commit, the exact `bun --revision` output, and the trusted single-file bundle's SHA-256.
The verifier extracts a private source tree from the commit and uses the frozen lockfile without running installation scripts.
It refuses a dirty checkout, archive filters that change the committed files, unresolved build imports, external modules outside the allowed file and path built-ins, or a different bundle digest.
The protected Job runs the verified bundle against the read-only capture without installing packages.
