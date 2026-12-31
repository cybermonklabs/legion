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

In staging, `create` and `cleanup` accept `--recovery-hook ABSOLUTE_PATH`.
The runner passes one phase argument and one JavaScript Object Notation (JSON) object on standard input to the executable.
It continues only if the executable exits zero and keeps the hook's output out of the runner's result.
`before-create` receives `label`, `title`, `target` and `session` before issue creation and requires `DISPATCH_SESSION_ID` to be set.
`before-stop` receives the owned `issue` and stop `kind` before a status write.
The runner reads the owned stopped `issue` anew and passes it to `before-refs` immediately before each pull request close or branch deletion.
If no refs need a change, the runner performs the same check before it writes the cleanup receipt.
Triage cleanup also passes the stopped read from its status write to `before-refs`.
`before-refs` returns the latest verified stopped issue as JSON on standard output.
With the hook enabled, `cleanup.json` records the `status` and `last_seq` from the last authorization.

The Codex recovery driver shares one 180-second deadline with the staging runner for each cleanup turn.
That deadline covers the stop and ref authorization hooks, the stop and ref writes, and the cleanup receipt.

The capture index lists saved files and errors by name.
The run's branches and pull requests are discovered whole or not at all: a read that fails leaves the manifest as it was, records the error under `inventory.json`, and writes no `prs.json`, so a judge never takes part of the run's pull requests for the whole.
`issue.json`, `events.json`, `steps.json`, `role-holders.json`, `board.json`, `daemon.json`, `results.json`, `results.txt`, `handoffs.json`, and `handoff-bodies/` retain the actual Dispatch responses.
`steps.json` keeps each role's actual start and end times; for a child run, pod identity must also come from the staging receipt reader.
The selected version's native blocks are in `plan-version.json` when the daemon recorded a selected plan; `plan-blocks.txt` is only the current document view.
`prs.json`, `pr-N-reviews.json`, `pr-N-checks.json`, and `pushes.json` capture the tracked GitHub records.
Single-node captures also keep `repository.json` and `default-branch-rules.json` so a judge can identify each pull request's required checks at the captured head.

In staging, `CODEX_RECOVERY_OBSERVE_NATIVE=1` records native observations for `start` and `capture`, and for `create` and `cleanup` when a recovery hook is configured.
The runner requires a Dispatch client that supports staging issue observation v1 and records issue reads, event pages and available workflow revisions in `recovery-observations.jsonl`.
In this mode, `capture` skips `results.txt`, `plan.md`, and `plan-blocks.txt`.
It still captures `results.json` and the selected immutable `plan-version.json` when available.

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

## Rebuild a protected reader

Run the bundle verifier from a pristine checkout of the reviewed source commit, outside the reader Job:

```sh
bash /path/to/staging-reader-bundle.sh COMMIT BUN_REVISION ENTRYPOINT SHA256 NEW_OUTPUT
```

Use the full source commit, the exact `bun --revision` output, and the trusted single-file bundle's SHA-256.
The verifier extracts a private source tree from the commit and uses the frozen lockfile without running installation scripts.
It refuses a dirty checkout, archive filters that change the committed files, unresolved build imports, external modules outside the allowed file and path built-ins, or a different bundle digest.
The protected Job runs the verified bundle against the read-only capture without installing packages.
