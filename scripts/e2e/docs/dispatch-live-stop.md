# dispatch-live-stop.sh

- `dispatch-live-stop.sh`

  Chromium presses Stop on a real Oh My Pi session, then sends another message to the same process.
  The proof checks the session file, Dispatch's stored receipts, the NATS control subject and the stop log.
  It compares the base and released plugins, the released CLI and the production dashboard.
  It runs against a local stack and needs no model provider key.

This proof stops a running turn from Dispatch's live view.
It runs on Linux with Go, Bun, Git history, `jq`, `curl`, `psql`, `tar` and Python 3.
Set `LEGION_TEST_PG_DSN` to a loopback PostgreSQL server with pgvector in its template database.
The script creates and drops only its own database.
It builds the checkout and the comparison commits under `TMPDIR` and starts an Envoy listener, NATS and two Dispatch processes on loopback.
They share the database and bus.
Each Dispatch process serves a different dashboard.
The only model endpoint is a local stand-in.
It answers text, calls `sleep 60`, or streams for 60 seconds.
The queue check holds a streaming reply.
Oh My Pi can move a sleeping bash tool to the background and run the next Send before Stop.

Read `.commit` from production Dispatch's `/healthz` into `production_commit`.

```sh
LIVE_STOP_OLD_WEB_COMMIT="$production_commit" bash scripts/e2e/dispatch-live-stop.sh
```

- `LIVE_STOP_OLD_WEB_COMMIT` is required and must name that commit in local Git history.

- `LIVE_STOP_BASE_COMMIT` defaults to `git merge-base HEAD origin/main`.
  The script packs the base commit's pi-envoy as the negative control.

- `LIVE_STOP_RELEASED_PI_ENVOY` defaults to `21.71.0`.
  The script prints the release tag and commit.
  An override needs its local Git tag.

- `LIVE_STOP_CHROMIUM` defaults to `/usr/local/bin/chromium`.
  `LEGION_TEST_OMP` defaults to `/opt/omp/bin/omp`.

- `LEGION_E2E_NATS_BIN` can name a local `nats-server`.
  If unset, the script builds v2.15.1 inside the run's directory.

- `LIVE_STOP_ONLY` takes comma-separated check names.
  The selected checks run in the order below.
  A check can prepare its own stopped turn or withdrawal when the earlier check did not run.

- `LIVE_STOP_BUILD_CACHE` can name a directory you created under `TMPDIR`.
  The script reuses Go and Bun build inputs there and leaves that directory for you to remove.

| Check | What it verifies |
| --- | --- |
| `stop-running-turn` | The browser click ends the active bash turn, with at most 2 seconds between the click and the saved abort, and the page says the turn stopped. |
| `next-message-same-session` | The same Oh My Pi process and session answer the next Send. |
| `queued-send-runs-after-stop` | Oh My Pi holds the next Send in its steering queue during the first reply, then records the abort, publishes an idle frame and a new turn id, and runs the queued Send with Stop available again. |
| `base-plugin-negative-control` | The base plugin finishes its bash turn while the page offers no Stop and says the session does not report its turns. |
| `nothing-to-stop-when-idle` | Stop answers `nothing_to_stop` and changes no session entry. |
| `ended-turn-stops-nothing` | Stop names a past turn, and the current turn finishes on its own. |
| `press-as-turn-ends` | When the session ends its turn without publishing a frame, the stale Stop press reports that there was nothing to stop. |
| `cannot-stop-sessions` | Neither session shows Stop: one gives its reason, and the silent session shows that it is not answering. |
| `codex-session` | The rig reports whether Codex is installed and why it starts none; the live-view browser matrix covers the corresponding page states. |
| `who-may-stop` | Unauthenticated, shared bearer and malformed-session requests publish no interrupt, while a trusted-header person and a personal token with `person` scope each stop a turn. |
| `withdrawn-not-run` | Both people see the same two withdrawal marks, including after reload; HTTP omits `withdrawn_at` on the other session's attempt, the released CLI reads the body, and Send again stores one new message. |
| `released-pi-envoy-ignores-interrupt` | Stop times out in five seconds, the turn finishes, and the released plugin answers a later replay. |
| `old-page-ignores-turn-frame` | The older page receives a withdrawal event and shows its normal update banner, with the same conversation and without Stop or withdrawal marks. |
| `stop-log-line` | Dispatch logs each admitted Stop once, with caller, plugin, outcome, elapsed time and withdrawal counts. |

The script prints the evidence directory under `TMPDIR`.
It contains the transcript, Playwright traces, screenshots, the session files and service logs.
The transcript records the Stop click and its time to the saved abort, the unchanged session id and PID, withdrawn receipt ids and the refused calls that published nothing.
