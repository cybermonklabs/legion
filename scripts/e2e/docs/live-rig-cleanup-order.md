# live-rig-cleanup-order.sh

- `live-rig-cleanup-order.sh`

  a cleanup a live proof gives the rig's `r.cleanupAfterPanes` runs only once the rig's runtime has stopped every pane ([`packages/daemon/internal/daemon/RIG.md`](../../../packages/daemon/internal/daemon/RIG.md), "Starting the rig in Go"), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names, with the Envoy listener release production pins, a `nats-server` of the run's own with the grants production renders, and one real `legion worker-shim` around a real Oh My Pi with this checkout's two plugins, which reaches the daemon through a proxy of the driver's own:
  the proxy holds the worker's ready request unanswered, and its cleanup reads that the worker has stopped.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git`, `jj` 0.38 or later and `bun`; no cluster, no container, no tmux and no model key, so a Legion pod and `e2e.yaml`'s hosted runner both run it

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/live-rig-cleanup-order.sh     # → "rig cleanup order e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

A server a proof puts between the panes and the daemon, closed in the proof's own `t.Cleanup`, closes while the panes still run, since the rig registers its runtime's cleanup first.
`httptest.Server.Close` then waits for every pane request nothing answers, and the teardown waits until Oh My Pi gives up on each one: 5m48s of each run of a proof that held one.
This proof holds the order that keeps that wait out.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar`, `python3` and `bun` (after `bun install --frozen-lockfile` at the checkout's root).
In an issue pod it runs from a clone of the head under `$TMPDIR`, as [`live-rig-smoke.sh`](./live-rig-smoke.md#live-rig-smokesh) does.
The hosted runner runs it, and this starts one run of its row at a branch's head:

```sh
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=live-rig-cleanup-order
```

The nightly run makes it on `main` too, since its row sets no `dispatch_only`.

Its inputs:

- `LEGION_TEST_PG_DSN`, required: the PostgreSQL the daemon migrates and runs on, on a loopback host, refused with exit 2 otherwise; the script starts none and prints none of it.

- `LEGION_OMP_PATH`, required: the Oh My Pi the pane runs, an executable.

- `LEGION_E2E_NATS_BIN`, optional: the nats-server to run; when it is unset, the run installs [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s pin with `go install`.

- `LIVE_RIG_CLEANUP_ORDER_EVIDENCE_DIR`, optional: the evidence directory, kept and printed, by default a fresh one under `TMPDIR` (or `/tmp` when it is unset).

- `LIVE_RIG_TEST_TIMEOUT`, optional: the driver's `-test.timeout`, `90m` when it is unset.

The pane takes the driver's stand-in model (`standin`), so a run that names a model key is refused with exit 2, and the script takes no argument.
The five checks are [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` on a loopback host, the tools on PATH, the checkout's `node_modules`, an executable `LEGION_OMP_PATH`, a `nats-server` named or installed, and no model key |
| `pinned-listener` | the listener of `testenvoy.PinnedRevision` built as its image builds it, and the grants of `testenvoy.PinnedGrantsRevision` read into `grants.json` |
| `driver` | a test binary of `TestTheRigStopsWorkersBeforeItsDaemonProxy` (`internal/daemon/rig_cleanup_live_test.go`, `-tags e2e`) |
| `proof` | the worker sends its ready request through the proxy and is running while the proxy holds it, and at the end of the test, the proxy's cleanup, given to `r.cleanupAfterPanes`, finds the worker stopped; otherwise the test fails with `the worker is still running when its daemon proxy begins cleanup`, and where that cleanup never ran, a cleanup the test registered before `startRig` fails it with `the cleanup given to cleanupAfterPanes never ran` |
| `teardown` | after the driver exits, whatever its status, no process carries the run's mark |

A control is a build whose `cleanupAfterPanes` registers the cleanup on the test itself, the order before the rig had the call: its run fails in `proof` at that line.
