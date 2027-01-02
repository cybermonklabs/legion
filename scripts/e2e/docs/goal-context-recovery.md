# goal-context-recovery.sh

The proof reads what a real Oh My Pi architect sends to its model.
It starts the Legion daemon, Dispatch, a private NATS broker, and the pinned Envoy listener that [`lib/pinned-listener.sh`](./lib/live-rig.md#libpinned-listenersh) builds.
The architect runs under `legion worker-shim` with both plugins packed from the checkout.
A local Anthropic Messages stand-in saves the request bodies and answers turns and handoff summaries.
No model key or external model is needed.

Run from the repository root on Linux with Go, Git, jj 0.38 or later, Bun, jq, tar, Python 3, and libpq.
Install the Bun workspace dependencies with `bun install --frozen-lockfile` before the run.
Use an absolute path to an executable Oh My Pi and a loopback PostgreSQL server that permits creating scratch databases.
The proof uses separate databases for Legion and Dispatch.
`LEGION_E2E_NATS_BIN` can name a local `nats-server`; otherwise the runner builds the repository's pin.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  LEGION_OMP_PATH=/path/to/omp \
  bash scripts/e2e/goal-context-recovery.sh
```

The unchanged run exits 0 and prints `goal context recovery e2e: PASS in <n>s`.
The goal-check interval is 1,440 minutes so a scheduled check does not supply any of the test turns.
The driver checks the first direct provider request after compaction, restart and handoff.
It skips the compaction's handoff summary request when selecting the first direct request.
The test changes the outcome in `goal-check.md` before the fresh session.
This distinguishes a fresh read from a replay when the plan and spec versions stay the same.

- **Warm architect:** The first request contains one goal context with approved spec 1 and registered plan 1.

- **Ordinary wake:** The daemon delivers a `phase-finished` notice to the same session and process.
  The driver finds the first request that carries that notice's unique marker and checks that it contains no goal context.

- **Compaction:** Dispatch approves spec 2.
  `legion claims compact` writes a handoff to the same session file.
  The next direct request contains one context with spec 2 and plan 1.

- **Restart:** The architect registers plan 2 with `register_plan`.
  The test kills the pane's process group.
  The daemon relaunches the same session, whose first request contains one context with spec 2 and plan 2.

- **Handoff:** `legion claims retry --fresh-session` starts a new process and session.
  Its first request contains one context with spec 2, plan 2, and the changed outcome.

Run the same command with each `GOAL_CONTEXT_CONTROL` below.
Each control changes one part of the goal hook in a temporary plugin source tree before the normal pack step.
It does not change the working checkout or the assertions.
The driver logs the baseline and changed hook source digests.
A control counts only when the command exits 1 and prints its `CONTROL <name>:` line.
An early failure or an unexpected pass exits 2 without that line.

| `GOAL_CONTEXT_CONTROL` | Required failure |
| --- | --- |
| `off` | `compact: goal context marker count = 0, want 1` |
| `memo` | `compact: goal context lacks "Approved spec version: 2"` |
| `every-wake` | `ordinary-wake: goal context marker count = 1, want 0` |

`GOAL_CONTEXT_RECOVERY_EVIDENCE_DIR` names a new directory for a run's evidence.
If unset, the script creates one under `TMPDIR` and prints its path.
Keep `proof.log` with the numbered request bodies and `model-requests/index.jsonl`.
The same directory contains the daemon, Dispatch, listener, broker, and pane logs.
