# Mid-turn task proof on main

This branch runs `mid-turn-task.sh` on the unmodified main daemon. It uses scratch Dispatch, a real Envoy listener, and a real Oh My Pi pane running this checkout's worker shim and plugins. A loopback model stand-in asks the pane to run a tool the proof can hold. The listener observer forwards task publications unchanged and records their answers; it never sends a task of its own.

Run it on a Linux host with Go, Git, Jujutsu, Bash, tar, awk, Python 3, libpq, jq and Bun, with the Oh My Pi build pinned by `.omp-pin` and a loopback PostgreSQL with pgvector and database creation rights:

```sh
bun install --frozen-lockfile --ignore-scripts
LEGION_OMP_PATH=/absolute/path/to/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/mid-turn-task.sh
```

On the hosted runner, use `gh workflow run e2e.yaml --ref <branch> -f script=mid-turn-task`. The workflow supplies the tools and PostgreSQL. The script needs no model credential. Download the evidence and read `proof.log`, `pane-rpc.jsonl`, and `daemon.log`.

## Expected result

1. `tool-running` must pass. The operator delivers the first task while the claim is ready or idle. The daemon [writes its prompt on the worker stream](https://github.com/cybermonklabs/legion/blob/4c1f1df4943965bf9f7744cef03b2b0f69e225e1/packages/daemon/internal/supervise/delivery.go#L2634-L2636). The real pane emits `agent_start`, the daemon [records the claim working and confirms the task](https://github.com/cybermonklabs/legion/blob/4c1f1df4943965bf9f7744cef03b2b0f69e225e1/packages/daemon/internal/supervise/table.go#L2912-L2965), and the pane starts the tool. The driver requires both the store confirmation and the tool's start in the pane's Remote Procedure Call (RPC) output. It does not require an Envoy card for the first task.
2. `published-during-tool` must fail. Main [routes a working claim to queue-only delivery](https://github.com/cybermonklabs/legion/blob/4c1f1df4943965bf9f7744cef03b2b0f69e225e1/packages/daemon/internal/supervise/table.go#L1872-L1875). A newer task [replaces an already confirmed task](https://github.com/cybermonklabs/legion/blob/4c1f1df4943965bf9f7744cef03b2b0f69e225e1/packages/daemon/internal/supervise/delivery.go#L986-L1008) and is written to the store, but the daemon does not send it while the claim is working. The driver accepts the expected failure only when the newer task is queued, neither delivered nor confirmed, the original tool still runs, and no newer-task publish reached the listener observer.

```text
FAIL published-during-tool: the newer task was queued but not published while the tool was running
```

A setup or build failure, a refused operator request, or a different failure line is not evidence of the hold. On an Envoy-delivery branch, the same Go driver also checks `card-at-next-step` and `settled-at-run-end` after the listener answers the newer task's publish.
