# lockout-generations.sh

The current process of a claim takes its worker stream from an older process, which the daemon tells to stop.
The driver is `TestTheCurrentProcessWinsItsWorkerStreamLive` in `packages/daemon/internal/daemon/lockout_live_test.go`, behind the `e2e` build tag.
It uses [the daemon's live-proof rig](../../../packages/daemon/internal/daemon/RIG.md): the whole daemon, a loopback PostgreSQL, the pinned Envoy listener, NATS with production's grants, three implementer claims and a controller the daemon launches.
Each claim runs a real `legion worker-shim` around the pinned Oh My Pi, with this checkout's plugins and turns on the model gateway.
The implementers answer their initial task and stand idle before the steps run.

Run from the checkout after `bun install --frozen-lockfile`, on Linux with `go`, `git`, `jj` 0.38 or later, `awk`, `tar`, `python3` and `bun`:

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  LEGION_E2E_MODEL_BASE_URL='<anthropic-messages endpoint>' \
  LEGION_E2E_MODEL_KEY_FILE='<gateway key file>' \
  bash scripts/e2e/lockout-generations.sh
```

`LEGION_E2E_MODEL_KEY_COMMAND` can name a command that prints the key instead of a key file.
`LEGION_E2E_MODEL_BASE_URL` defaults to `ANTHROPIC_BASE_URL`.
A gateway and a key are required; this proof takes no scripted model stand-in.
It needs no tmux, container or Kubernetes context.
Its `elsewhere` row in `.github/e2e-scripts.json` keeps it off the hosted runner, which has no gateway key.
In an issue pod, use a clone under `$TMPDIR` and the pod's own `LEGION_TEST_PG_DSN`, never the sessions database that `OMP_SESSION_SQL_DSN_FILE` names.

## The six steps

| Step | What it checks |
| --- | --- |
| 1 | Runtime reports A gone while A stays connected; A receives no shutdown before B's first hello, then receives shutdown and ends within its grace plus five seconds; B binds after A closes and within two minutes of its first hello, and answers `get_state`; refusals and the one successful stop-write record name the claim and both generations; A's one stale `StreamClosed` is dropped, with no process probe from A's close until B is ready |
| 2 | A second shim C using B's boot token is refused with the claim and both generations, receives no frame, keeps running, and does not replace B's registration |
| 3 | Stubborn A2 stays running and bound for ten minutes while the newer shim stays refused; A2's reported end charges exactly one launch failure, logged before the newer's first hello, as any death does; from that hello no later generation or launch failure appears; the registration deadline is held; one fleet alert names both generations five minutes after the first hello, with a ninety-second allowance; the same controller session holds its role live at both ends, receives at least one stored tick in the window and receives no daemon notice naming the claim; a stored message that names a source session was sent by an agent session, not the daemon, and is left out, each with a line naming its stream sequence, its session, when and on which subject it was stored, and whether it names the claim |
| 4 | Hold A2's redials and cut its connection; the newer binds within two minutes; release A2, whose stale redial receives shutdown before closing and whose process ends within its grace plus five seconds; the newer remains bound |
| 5 | Repeat the lock-out on the third claim, restarting the daemon between cut and release; the newer binds after restart; A3 is recognised as stale, told to stop and ends, with no `unknown boot token` refusal; where A3 gets no stop frame, as over the base, the step reads A3's redials after the restart instead, until three were refused or twenty seconds passed, and fails at `stop-frame` only when every redial was refused `unknown boot token` with nothing sent and A3 still runs, else at `base-redial-refused` or `base-older-keeps-running` |
| 6 | A never-minted token gets at least three `unknown boot token` refusals within twenty seconds, no frame, and leaves its shim running |

The controller wakes every thirty seconds during the proof.
The ten-minute window passes the rig's six-minute registration deadline without shortening production's lock-out or alert timers.
Each step prints its times and records between `== <step>` and `ok <step> (<n>s)`, or fails at a named assertion.
The surrounding [live-rig checks](lib/live-rig.md) build the listener and driver, run the proof and check teardown.
A successful full run ends with `lockout generations e2e: PASS in <n>s (evidence: <dir>)`.

## The base control

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  LEGION_E2E_MODEL_BASE_URL='<anthropic-messages endpoint>' \
  LEGION_E2E_MODEL_KEY_FILE='<gateway key file>' \
  bash scripts/e2e/lockout-generations.sh --base-commit <rev>
```

The revision must be in the checkout's history.
The script creates a detached worktree under `$TMPDIR` and lays this checkout's `internal/testenvoy`, every `rig_*_test.go`, `localruntime_live_test.go`, `lockout_live_test.go`, `testdata/rig` and `lib/live-rig-grants.go` over it.
The daemon, `legion` and plugins remain the base's.
It installs the worktree's Bun dependencies and runs step 1 alone, then step 5 alone, each on a rig of its own, then removes the worktree.
No new production Go symbol appears in the driver, so it compiles over the base.

The control passes only when both steps fail at `stop-frame`.
Step 1's failure sentence holds both `got no stop frame` and `already bound to a live stream`, and says whether A's connection ended during the ninety-second wait or remained open through it.
Step 5's sentence says that after the daemon restart A3's redials were refused `` `unknown boot token` `` and that A3 was still running at the window's end: the base's restarted daemon no longer knows a replaced launch's boot token.
A build failure, a skipped test, a different assertion failure, an unexpected pass of either step or failed teardown fails the control.
Its final line is `lockout generations negative control: PASS in <n>s (evidence: <dir>)` on success.

`LOCKOUT_GENERATIONS_EVIDENCE_DIR` selects the kept evidence directory; otherwise the script creates one under `$TMPDIR`.
It holds `negative-control.log` for the control, plus `base-tree.log`, and the rig's `transcript.log`, `proof.log`, `daemon.log`, `model.txt`, listener build and pin records, `grants.json`, `nats.log` and pane logs of step 1's run; `step5/` holds the same records of step 5's run.
`LIVE_RIG_TEST_TIMEOUT` sets the driver's timeout, default ninety minutes, and `LEGION_E2E_NATS_BIN` can name an existing `nats-server` instead of installing the shared library's pin.
