# A newer task reaches a pane during its run

`mid-turn-task.sh` boots the real daemon and a scratch Dispatch on loopback PostgreSQL. It starts the real Envoy listener and one real Oh My Pi pane under `legion worker-shim`, with the checkout's pi-legion and pi-envoy plugins. A local model stand-in asks the pane to run a test tool that cannot finish until released. The proof uses only local services and their test credentials, not a model gateway or a deployed service.

## Run it

On a Linux checkout with Go, Git, Jujutsu (`jj` 0.38 or later), Bash, tar, awk, Python 3, libpq, jq and Bun:

```sh
bun install --frozen-lockfile --ignore-scripts
LEGION_OMP_PATH=/absolute/path/to/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/mid-turn-task.sh
```

Use the Oh My Pi build named by `.omp-pin` and a loopback PostgreSQL with pgvector and a role that can create databases. The proof creates and drops its own databases. Set `MID_TURN_TASK_EVIDENCE_DIR` to keep evidence at a chosen path; otherwise the script prints the path it created.

The GitHub-hosted job provides the tools and PostgreSQL. These scripts run by dispatch only:

```sh
gh workflow run e2e.yaml --ref <branch> -f script=mid-turn-task
gh workflow run e2e.yaml --ref <branch> -f script=busy-relaunch-delivery
gh workflow run e2e.yaml --ref <branch> -f script=approved-version-news
```

The `approved-version-news` dispatch runs only part one. Its inventory row supplies the existing `--part one` arguments. Part two still needs a model gateway and runs outside this workflow.

## Evidence

Read the named steps in `proof.log`:

| Step | Required observation |
| --- | --- |
| `tool-running` | The pane starts a run and enters the held tool. The daemon's store says the claim is working and has confirmed the first task. |
| `published-during-tool` | The operator queues the newer task. Envoy answers with a new event ID for the same pane's session and the publish names the earlier delivery it replaced. The driver reads the answer within 10 seconds without letting the tool return. |
| `card-at-next-step` | The pane writes the slow tool's result, then `message_end` for a custom `envoy-message` with that exact `details.event_id`. The model's next request carries both. With the response held open, the store shows that delivery confirmed but not yet run. |
| `settled-at-run-end` | The pane writes the terminal `agent_end` without an intervening run boundary. The daemon's first terminal end log for the claim names the newer delivery, and the store no longer holds its pending row. |

`pane-rpc.jsonl` is the pane's actual Remote Procedure Call (RPC) output, copied on its way to the worker shim. The file records the run boundaries that the persistent session file (`session.jsonl`) does not. `daemon.log` records the daemon's take and end; `proof.log` names the matching event and delivery IDs and the relevant lines in the RPC capture.

## Negative control

On the main-based control branch, the daemon starts the first, idle task with a worker-stream prompt. The driver accepts that carrier for the first task: the store must confirm the task and the pane must start its tool. When the claim is working, main [queues the newer task without sending it](https://github.com/cybermonklabs/legion/blob/4c1f1df4943965bf9f7744cef03b2b0f69e225e1/packages/daemon/internal/supervise/table.go#L1872-L1875). The control branch adds the driver and its fixtures but does not change the daemon.

For a local control on the Envoy branch, give the same command `--control`.
It uses [`copy_checkout`](./lib/copy-checkout.md) to copy the working files and applies `controls/mid-turn-task/hold-while-working.patch` to restore the working-state hold in `sendPending`, without changing either carrier.
Both controls must pass `tool-running` and fail with this exact line:

```text
FAIL published-during-tool: the newer task was queued but not published while the tool was running
```

That line requires the newer task to exist in the store, no publish of it to have reached the listener front, and the original tool still to be running. A build error or a refused command is not the expected failure.

Run `gh workflow run e2e.yaml --ref <main-based-control-branch> -f script=mid-turn-task` to observe main's hold. The job must be red and its downloaded `proof.log` must contain the exact line above. Dispatch the unpatched Envoy branch with the same script name for the green run.
