# An architect's plan task on an existing pull request

`plan-task-pull-request.sh` checks that an issue's architect can write a task that names an existing pull request and that Legion runs that task on the named pull request.
The fixture opens a bot pull request from `deps/x` into `main` in `acme/widgets`.
Dispatch did not open the issue for that pull request, so Legion needs the plan's `pull_request` attribute to find it.

## Run it

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/plan-task-pull-request.sh
```

Use a Linux checkout with Go, Git, jj 0.38 or later, jq, awk, Python 3, libpq, and Bun after `bun install` at the repository root.
The script starts its own NATS server or uses the executable named by `LEGION_E2E_NATS_BIN`.
The PostgreSQL server must run on loopback and offer pgvector.
The user in `LEGION_TEST_PG_DSN` must be able to create and drop databases.

To run it from a pushed branch, use `gh workflow run e2e.yaml --ref <branch> -f script=plan-task-pull-request`.
See the [hosted runner guide](github-hosted-runner.md#proof-scripts) to download the evidence.

## What the checks judge

The control runs first.
It builds Dispatch with a Go overlay that replaces the block manifest with the one of the reader release before `plan_task.pull_request` first becomes writable, read whole from its pinned commit (`reader_commit` in the script), which the script fetches one commit deep when a shallow checkout lacks it.
The script refuses a pinned manifest whose version is not the one before the first writer, and the build does not change the checkout's manifest.
The head run uses the checkout's unmodified Dispatch build and starts only after every control check returns its expected negative result.

Both runs use the issue's registered architect session with the fixture's Dispatch agent token and run the real command-line client under Bun.
The architect writes `plan.md` with task `t`, the bot's pull request, and the steps `reviewer acceptance:owner`.

- `served-schema`: The control serves the attribute at a version that can read but cannot create it.
  Head serves the attribute at a version that can create it.

- `architect-cli-write`: In the control, the command fails with the attribute's exact write refusal.
  The issue summary must list the spec but no `plan.md`.
  On head, the command succeeds and reading version 1 with `?blocks=true` returns task `t` with the bot's pull request and the requested steps.

- `plan-taken`: In the control, an architect's `register_plan` call for a missing artifact returns `404 ARTIFACT_NOT_ON_ISSUE` and the daemon has no plan, task or plan-step rows.
  On head, Legion records version 1 of the plan and returns task `t` with its two steps.

- `runs-on-the-pr`: The control does not reach this check.
  On head, the reviewer gets the bot's head in a checkout of `deps/x` and attests it.
  The owner accepts and the merger merges that pull request.
  No implementer starts and no additional branch or pull request appears.
  `deps/x` still points to the bot's head, which is now an ancestor of `main`.
  Dispatch's step and merge records name the bot's pull request.

The runs share one single-node NATS server, emptied before each run.
Each run starts its own Envoy listener, Dispatch database and Legion daemon store.
A stand-in serves GitHub's API over a real Git repository.
The driver plays the roles over Legion's worker stream in a simulated pod, so it needs no GitHub credential, model, cluster or deployed service.

## Evidence

`PLAN_TASK_PULL_REQUEST_EVIDENCE_DIR` sets the output directory.
With no value, the [live proof harness](lib/live-daemon-proof.md) keeps and prints a fresh directory under `TMPDIR` (or `/tmp`).
`proof.log` records the checks, their observations and `ok` or `FAIL` for each `run/check`.
The root also contains `transcript.log` and `nats.log`.
Each of `control/` and `head/` contains `daemon.log`, `dispatch.log`, `listener.log` and `architect-cli-write.txt` with the command's exit code and output.
A failed control stops the driver before the head run.
