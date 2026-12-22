# staging-run.ts

The runner creates one staging issue, hands it to the real daemon, captures the native records, and cleans up the resources that belong to that issue.
It does not score agent behavior or simulate approvals, checks, or completions.
A case drives those changes through the application and GitHub between runner commands.

Set `STAGING_RUN_DISPATCH_URL`, `STAGING_RUN_PROJECT`, `STAGING_RUN_REPOSITORY`, and `STAGING_RUN_BROKER_URL` to the approved staging target and run with the staging pod's identity.
Repository operations use the pod's configured GitHub identity.
For a scratch rehearsal, set `STAGING_RUN_TARGET=scratch`, use explicit loopback HTTP origins for Dispatch and `STAGING_RUN_GITHUB_URL`, and supply the scratch Dispatch CLI's token as `STAGING_RUN_SCRATCH_TOKEN`.
The runner never defaults to the operator's Dispatch or repository.

Call each command as `bun scripts/e2e/staging-run.ts COMMAND --run-dir DIR`.
Use a different private directory for each issue; `create` refuses to reuse an existing directory.

- `create --case LABEL --spec-file FILE [--plan-file FILE] [--verification-file FILE] [--parent ISSUE]`
  creates an unadmitted issue and writes its key and bound target to `manifest.json`.
  A parent must be another runner issue in the same project and repository.
  `{{ISSUE}}` in the plan or verification document becomes the new issue key.

- `start` adds the Legion label and sets the issue to `todo`.
  The architect registers the plan through its own tool.

- `track-branch --name BRANCH` records a branch named `legion/ISSUE` or `legion/ISSUE.task`.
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
  It discovers pull requests from native step attribution and the issue's branch family.
  It closes owned open pull requests and deletes only owned branches.
  It does not delete Dispatch issues or touch the default branch.
  It writes `cleanup.json`.

The capture index lists saved files and errors by name.
`issue.json`, `events.json`, `steps.json`, `role-holders.json`, `board.json`, `results.json`, `results.txt`, `handoffs.json`, and `handoff-bodies/` retain the actual Dispatch responses.
`steps.json` keeps each role's actual start and end times; for a child run, pod identity must also come from the staging receipt reader.
The selected version's native blocks are in `plan-version.json` when the daemon recorded a selected plan; `plan-blocks.txt` is only the current document view.
`prs.json`, `pr-N-reviews.json`, `pr-N-checks.json`, and `pushes.json` capture the tracked GitHub records.

When supplied, `STAGING_RUN_TRANSCRIPT_READER` names an absolute executable that reads one authenticated session as JSON given `--session ID`.
This is the evidence reader supplied by staging, including subagent records when that reader holds them.
The runner writes its checked-scope output to `sessions/ID.json`; `sessions/ID-messages.json` separately holds Dispatch-targeted messages and is not a substitute for the transcript.
When configured, `STAGING_RUN_CONTROLLER_READER` names an absolute executable the runner calls with `--issue KEY --label LABEL`.
Its JSON goes to `controller-receipts.json` without normalization; this allows staging to supply pod identity, raw daemon tick, outbox, and Envoy holder receipts together.
The corresponding transcript read must retain original agent events, including `agent_end`; the runner does not infer them from step timing.
A missing reader, unavailable transcript or refused read is recorded as missing evidence.
Keep these records private; attach only reviewed excerpts to shared work records.

Run `bun test scripts/e2e/staging-run.test.ts` to check the target guard.
Set `STAGING_RUN_TEST_URL` and `STAGING_RUN_SCRATCH_TOKEN` to a private scratch Dispatch with the `STAGERUN` project to run the lifecycle test.
It uses a real Git repository behind a local GitHub stand-in and proves ownership-scoped cleanup, not a protected GitHub merge, a real agent turn, or a staging acceptance result.

## Check captured guidance and order

`staging-guidance-run.ts` and `staging-order-run.ts` still create, start, capture, and clean up their runs.
They save `case.json` in each private issue directory and use the same assertions as the standalone reader.
Pass one issue directory, such as `<guidance-root>/guided`, not the parent directory passed to the writer.

```sh
bun --no-install scripts/e2e/staging-workflow-read.ts --run-dir DIR --case guidance-guided
```

- Guidance cases are `guidance-guided`, `guidance-unguided`, `guidance-continuation`, `guidance-custom-role`, `guidance-attestation`, and `guidance-sub-owner`.
  The writer checks that its fixture configuration covers every applicable case.
  For each case, `case.json` keeps the tested owner, the earlier issue, the daemon's selected artifact and version, and that case's expected behavior.
  The reader requires the native selected plan (`snapshots/submitted/steps.json` and `plan-version.json`) and the owner's raw transcript in `sessions/`.
  Neither the current plan nor a list of messages replaces those records.

- Order cases are `order-reviewer`, `order-tester`, `order-implementer`, and `order-planner`.
  The reader checks `snapshots/completed/steps.json` and the completed worker's raw transcript in `sessions/` against the submitted order and the inventory line saved in `case.json`.
  For `order-implementer`, the writer also saves `snapshots/completed/implementation-file.json` with the repository, recorded commit, file path, and file contents from that commit.
  The implementation report does not replace this file receipt.

The reader uses only files under the run directory.
It exits nonzero for missing or invalid required evidence and does not contact staging, read credentials, start helper processes, or write files.

For the protected evidence Job, build from a fresh checkout of the exact reviewed commit.
Use the dependencies in `bun.lock` (including Zod `4.3.6`) and record the full Bun revision.
Set `REVIEWED_COMMIT` to that full commit, `BUN_REVISION` to the approved build tool revision, and `BUNDLE_DIR` to a private output directory outside the checkout:

```sh
test "$(git rev-parse HEAD)" = "$REVIEWED_COMMIT" &&
  test -z "$(git status --porcelain --untracked-files=all)" &&
  test "$(bun --revision)" = "$BUN_REVISION" &&
  bun install --frozen-lockfile --ignore-scripts &&
  bun build scripts/e2e/staging-workflow-read.ts --target=bun --format=esm \
    --packages=bundle --reject-unresolved --minify --sourcemap=none --env=disable \
    --outfile="$BUNDLE_DIR/staging-workflow-read.mjs" &&
  sha256sum "$BUNDLE_DIR/staging-workflow-read.mjs"
```

Pin the bundle digest together with the reviewed source commit and the exact Bun runtime image digest.
In the Job, run `bun --no-env-file --no-install` on that bundle with the same `--run-dir` and `--case` arguments.
Do not install dependencies or invoke either writer in the Job.

Run the source and bundle against the same local fixtures:

```sh
bun test scripts/e2e/staging-workflow-read.test.ts scripts/e2e/lib/agent-workflow-observations.test.ts
STAGING_WORKFLOW_READ_TEST_ENTRY="$BUNDLE_DIR/staging-workflow-read.mjs" \
  bun test scripts/e2e/staging-workflow-read.test.ts
```
