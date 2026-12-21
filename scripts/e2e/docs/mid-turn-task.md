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

The base daemon's [`sendPending`](https://github.com/cybermonklabs/legion/blob/eee112d166fdc13f36c28d5243afa0499d56be9d/packages/daemon/internal/supervise/delivery.go#L1280-L1296) sends only when the claim is ready or idle. The base daemon speaks the prompt protocol, not the Envoy task protocol; swapping in that binary would also prevent this proof from starting the first tool on an Envoy task. The control keeps the test's listener, pane and task protocol intact and restores only the base's working-state hold in `sendPending`.

For a local control, give the same command `--control`. It copies the checkout, applies `controls/mid-turn-task/hold-while-working.patch` there and runs the same test. It accepts only a Go test failure that passed `tool-running` and printed this exact line:

```text
FAIL published-during-tool: the newer task was queued but not published while the tool was running
```

That line requires the newer task to exist in the store, no publish of it to have reached the listener front, and the original tool still to be running. A build error or a refused command is not the expected failure.

For the hosted control, apply the patch on a branch of the proof head, commit and push that control branch, and dispatch the same script by name. For example, from the control branch before committing it:

```sh
git apply scripts/e2e/controls/mid-turn-task/hold-while-working.patch
```

After pushing, run `gh workflow run e2e.yaml --ref <control-branch> -f script=mid-turn-task`. The job must be red and its downloaded `proof.log` must contain the exact line above. Dispatch the unpatched proof branch with the same script name for the green run.
