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

- `start` adds the Legion label and sets the issue to `todo`.
  The architect registers the plan through its own tool.

- `track-branch --name BRANCH` records a branch the run's issue owns: `legion/ISSUE`, `legion/ISSUE.task`, a later give of a task's name (`legion/ISSUE.task.N`, N from 2), or any of those with its `.join` branch, as the daemon names them.
  Use this before opening a pull request.

- `track-pr --number N` records a pull request whose head and base repositories match the run and whose branch belongs to its issue.

- `watch` accepts exactly one of `--until STATUS`, `--until-role ROLE`, `--until-event TYPE`, or `--until-plan`.
  `--timeout SECONDS` sets the limit (default 600).
  Event watches accept `--after-seq N`.
  Role watches accept `--session ID`; `--completed` requires a passed step.
  `--commit SHA`, `--fix-check ID`, and `--after-capture LABEL` select an ended step, excluding IDs in the named capture.
  `--until-plan` waits for the daemon's selected immutable version, not a draft upload.

- `capture --label LABEL [--session ID ...]` writes `snapshots/LABEL/` and prints its index.
  Use a new label for each capture.

- `cleanup` requires a capture, or `--abort` for an incomplete run.
  It preserves daemon-written `done`; otherwise it moves the owned issue to backlog to stop it.
  For admitted staging issues, `STAGING_RUN_STOP_COMMAND` is an absolute executable called with `--issue KEY --expected-sequence N`.
  It must use an authorized operator or the issue's authorized architect and verify that the daemon accepted the move before returning.
  An unrelated session's status write can be reasserted by the daemon and is not a stop.
  It discovers pull requests from native step attribution and the issue's branch family.
  It closes owned open pull requests and deletes only owned branches, the family `track-branch` names, the daemon's join branches among them.
  It does not delete Dispatch issues or touch the default branch.
  It writes `cleanup.json`.

The capture index lists saved files and errors by name.
The run's branches and pull requests are discovered whole or not at all: a read that fails leaves the manifest as it was, records the error under `inventory.json`, and writes no `prs.json`, so a judge never takes part of the run's pull requests for the whole.
`issue.json`, `events.json`, `steps.json`, `role-holders.json`, `board.json`, `daemon.json`, `results.json`, `results.txt`, `handoffs.json`, and `handoff-bodies/` retain the actual Dispatch responses.
`steps.json` keeps each role's actual start and end times; for a child run, pod identity must also come from the staging receipt reader.
The selected version's native blocks are in `plan-version.json` when the daemon recorded a selected plan; `plan-blocks.txt` is only the current document view.
`prs.json`, `pr-N-reviews.json`, `pr-N-checks.json`, and `pushes.json` capture the tracked GitHub records.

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

Run `bun test scripts/e2e/staging-run.test.ts` to check the target guard and the owned branch family; `//scripts:bun_test_e2e_drivers` runs it in CI.
Set `STAGING_RUN_TEST_URL` and `STAGING_RUN_SCRATCH_TOKEN` to a private scratch Dispatch with the `STAGERUN` project to run the lifecycle test.
It uses a real Git repository behind a local GitHub stand-in and proves ownership-scoped cleanup, not a protected GitHub merge, a real agent turn, or a staging acceptance result.

## Rebuild a protected reader

Run the bundle verifier from a pristine checkout of the reviewed source commit, outside the reader Job:

```sh
bash /path/to/staging-reader-bundle.sh COMMIT BUN_REVISION ENTRYPOINT SHA256 NEW_OUTPUT
```

Use the full source commit, the exact `bun --revision` output, and the trusted single-file bundle's SHA-256.
The verifier extracts a private source tree from the commit and uses the frozen lockfile without running installation scripts.
It refuses a dirty checkout, archive filters that change the committed files, unresolved build imports, external modules outside the allowed file and path built-ins, or a different bundle digest.
The protected Job runs the verified bundle against the read-only capture without installing packages.

## Check captured guidance and order

`staging-guidance-run.ts` and `staging-order-run.ts` still create, start, capture, and clean up their runs.
They save `case.json` in each private issue directory and use the same assertions as the standalone reader.
Pass one issue directory, such as `<guidance-root>/guided`, not the parent directory passed to the writer.

For the role-order check on one node, run `bash scripts/e2e/single-node-acceptance.sh --scenario order-judge --source CHECKOUT` after the deterministic order controls.
The scenario gives its four issues to the same Dispatch and daemon, captures the completed worker's local session through the daemon's claim record, and judges each issue before cleaning up its branches and pull requests.
If no review App is supplied, both roles use the implement App.
In that case the proof human opens the pull request in each fixture with a reviewer, so GitHub can accept the implement App's review.

```sh
bun --no-install scripts/e2e/staging-workflow-read.ts --run-dir DIR --case guidance-guided
```

- To run the guidance cases, see [Single-node guidance judge](plan-guidance.md#single-node-guidance-judge).
  Each `case.json` binds the tested owner session to the earlier issue and the daemon's selected artifact and version.
  The reader requires the native selected plan (`snapshots/submitted/steps.json` and `plan-version.json`) and the owner's raw transcript in `sessions/`.
  Neither the current plan nor a list of messages replaces those records.

- Order cases are `order-reviewer`, `order-tester`, `order-implementer`, and `order-planner`.
  The reader checks `snapshots/completed/steps.json` and the completed worker's raw transcript in `sessions/` against the submitted order and the inventory line saved in `case.json`.
  For a single-node reviewer, the reader pairs the completed session's `submit_review` receipt with the approved review on the recorded pull request and head.
  For testing and planning, it resolves the Dispatch handoff and checks the issue and step session before it reads the report body.
  For `order-implementer`, the writer also saves `snapshots/completed/implementation-file.json` with the repository, recorded commit, file path, and file contents from that commit.
  The implementation report does not replace this file receipt.

The reader uses only files under the run directory.
It exits nonzero for missing or invalid required evidence and does not contact staging, read credentials, start helper processes, or write files.

For the protected Job, use `scripts/e2e/staging-workflow-read.ts` as `ENTRYPOINT` in [Rebuild a protected reader](#rebuild-a-protected-reader).
Pin the verified bundle digest with the reviewed source commit and exact Bun runtime image digest.
Run `bun --no-env-file --no-install` on the verified bundle with the same `--run-dir` and `--case` arguments.
Do not invoke either writer in the Job.

Run the source and bundle against the same local fixtures:

```sh
bun test scripts/e2e/staging-workflow-read.test.ts scripts/e2e/lib/agent-workflow-observations.test.ts
STAGING_WORKFLOW_READ_TEST_ENTRY="$BUNDLE_DIR/staging-workflow-read.mjs" \
  bun test scripts/e2e/staging-workflow-read.test.ts
```
