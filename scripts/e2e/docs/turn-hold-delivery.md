# turn-hold-delivery.sh

- `turn-hold-delivery.sh`

  a phase task waits for another claim of its issue only while a turn of that claim runs, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with nine real `omp --mode rpc` panes over six issues under the real `legion worker-shim`, each carrying this checkout's two plugins, working a jj workspace of a clone the driver makes, and answered by a model stand-in of the driver's own, and each adoption made by the pane's own shim over its worker stream:
  a request the provider refused and Oh My Pi sends again within the same run holds the tester's task until the turn's actual end;
  an older plugin's report of such a refusal, which the running daemon receives, holds it too;
  and a turn that has ended holds nothing, though the implementer's stale-plugin relaunch still waits for the refresh gate.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git` and the worker image's `jj`; no cluster and no tmux, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run it

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/turn-hold-delivery.sh     # → "turn hold delivery e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml -f script=turn-hold-delivery                       # the same run on a GitHub-hosted runner
```

The live proof of the daemon's rule for a phase task that would adopt the working copy an issue's roles share: another claim of the issue holds it back only while a turn of that claim runs, one that started and has not ended, or while a send of that claim is on its way.
A turn that has ended holds nothing, whatever its outcome, and neither does a relaunch that waits for the stale-plugin refresh gate; a refused request of a run Oh My Pi goes on from ends no turn, and an older plugin's report of one does not either.
It runs on any Linux host with `go`, `git`, the worker image's `jj` (`packages/daemon/docker/worker.Dockerfile`'s `ARG JJ_TOOL`, which `e2e.yaml` installs with `.github/actions/install-jj`: the adoption's freshness check reads jj's debug output), `awk`, `tar`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no kube context and no tmux, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run it.
`LEGION_OMP_PATH` and `LEGION_TEST_PG_DSN` are required and mean what they mean for [`provider-error-retry.sh`](./provider-error-retry.md#provider-error-retrysh), the DSN's host must be loopback as it must there, and the broker is the run's own.
The four checks of the run are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, as for [`adoption-delivery.sh`](./adoption-delivery.md#adoption-deliverysh), and its `driver` check builds `TestATaskIsHeldOnlyByATurnThatRunsLive` (`internal/daemon/turn_hold_delivery_live_test.go`, `-tags e2e`); its `proof` check runs the three checks below, under a 30-minute deadline, each a subtest of its own printing what it drove and what it read back between its own `== <name>` and `ok <name>`.
A check that fails prints `FAIL <name> at <assertion>` in place of its `ok` line, naming the assertion it failed at where it names one, and the checks after it still run, so a negative control of one check reads that check's own failure; the test then fails, and so does the run.

## How long it takes

The whole job took 6 min 36 s measured on a GitHub-hosted runner, the proof 155 s of it; its row in `.github/e2e-scripts.json` gives it 35 minutes.
Nine panes each start Oh My Pi once, each tester's pane only once its check has the implementer in a turn, and the third check ends one other implementer's process and boots the daemon a second time with every other pane still running.

## The run

The driver boots the whole daemon through `run`, the function `legion start` calls, over the harness it shares with [`adoption-delivery.sh`](./adoption-delivery.md#adoption-deliverysh) (`adoptionProof`, in `internal/daemon/live_agent_proof_test.go`).
It seeds six issues, each its own tree holding an admission slot, so it sets `admission_cap` to 6, and prints it; `worker_boot_timeout_seconds` is 25 minutes, since each tester's launch waits for its check.
The first boot runs at the configuration's default pace, `worker_wake_burst` 1 and `worker_wakes_per_minute` 8.
Each check's issue is in `testing`: its tester is seeded mid-launch holding that phase's task, and its implementer mid-launch holding a warm-up task of no phase.
The third check's three other issues, A, B and C, are in `implementing`, each with its implementer mid-launch holding a warm-up task of no phase.
No pull request is recorded for any issue.
Each worker is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's own local runtime (`internal/daemon/localruntime_live_test.go`), with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own.
Each issue's roles work one jj workspace of a clone the driver makes, as a pod's do, and the runtime has the pane's own shim adopt the working copy over the claim's worker stream (`adoptWithin`), as the tmux runtime does.
Each tester's launch is held at its start (the runtime's `gate`) until its check has the implementer in a turn, so the tester reports ready while that turn runs, and the phase task its seed left pending is held: the daemon writes `supervise: a claim of this issue is in a turn; the phase task waits rather than adopt or start the working copy they share` with `claim` the tester's and `inTurn` the implementer's, which this page calls the hold record.
What stands in is each pane's model endpoint, one Anthropic Messages stand-in per claim that answers a turn with text until a check holds the turns that carry a word, and the two Apps' tokens, whose leases carry the bot identity the adoption sets as the working copy's author.
Each pane's operator overlay sets `retry.enabled: false`, so the host walks no fallback chain of its own.

## The stream that keeps a turn running

A check that must keep the implementer's turn running past Oh My Pi's wait for a stream's next event has its stand-in answer the turn's request with a valid Anthropic stream: `message_start`, then a `ping` event every 15 s, until the check ends the turn with the rest of a message of one text block.
No `PI_STREAM_FIRST_EVENT_TIMEOUT_MS` is set.
At each read that relies on that stream, the check reads that the one request is still open at the stand-in, that the stand-in has kept no other request of the turn, and that the claim is still working (`stream-open`).

The measurement it rests on was made on 2026-12-11 with the Oh My Pi build `.omp-pin` pinned that day, `github:cybermonklabs/oh-my-pi@18.18.6-sami.20261209-063202`, whose archive's sha256 is `24648f638424fa30434a5c8ee8bbec5fd9525f885e9bd70764e4acfd24537bf1`, against an `anthropic-messages` stand-in, with `retry.enabled: false` and no `PI_STREAM_FIRST_EVENT_TIMEOUT_MS`.
The build `.omp-pin` names now is unmeasured; each check verifies `stream-open` on the build its run installs.
The command:

```sh
omp --profile ping --model pingstand/pingstand-model --no-session -p "say ANSWERED"
```

- With `message_start` and then a `ping` event every 15 s for 660 s, then one text block and `message_stop`: one `POST /v1/messages?beta=true` at 16:54:50.070Z, the stream completed at 17:05:50.110Z after 660.0 s and 44 pings, no second request reached the stand-in, and Oh My Pi printed `ANSWERED` and exited 0.

- The control, the same stand-in with no ping during the 660 s: one request at 16:55:01.366Z, and Oh My Pi exited 1 after 310 s with `Anthropic stream stalled while waiting for the next event`.

So the pinned build gives a stream up after about 300 s with no event, and a ping every 15 s keeps one request open past 11 minutes with no retry.
The request's path carries a query string (`/v1/messages?beta=true`); the driver's stand-in reads the path without it, as Go's `URL.Path` gives it.

## The checks

| check | driven by | read back as |
| :--- | :--- | :--- |
| `refused-loop-holds` | the implementer, once it has answered its warm-up task, given the operator's task, whose request its stand-in holds unanswered until the tester is ready and the hold record is read; then that request answered 529 with `retry-after: 1`, a delay under the Oh My Pi client's own 60 s cap, which the client waits out and then sends the same request again within the same run, whatever `retry.enabled` says; the stand-in keeps that retried request open, and then completes it | the retried request at the stand-in within a minute (`retried`); while it is open, the implementer at the same generation in the same process, launched no more (`same-process`), the store's last turn of it still the one that started, with no end after its start, and no `supervise: a turn ended` for it since its task was delivered (`no-turn-end`), the tester's task still pending and undelivered, with no adoption for it and no request carrying it at its stand-in (`sent-in-turn`), a hold record written after the retried request (`hold-record`), and the stream still open (`stream-open`); once the request completes, the tester's task adopted and at its stand-in, each within 20 s (`sent-after-end`) |
| `legacy-refused-report-holds` | the implementer given the operator's task, whose request its stand-in keeps open; once the tester is ready and the hold record is read, the report an older plugin made of a refused loop of a run that goes on, posted to the running daemon's `POST /legion/v1/claims/turn-outcome` as the claim's boot-token caller: `bootToken` read from the file the runtime writes for the pane, `generation` the claim's current one, read from the operator claim API, `sequence` 1000, beyond what the real plugin counts in the check, `outcome` `refused`, `httpStatus` 429, and no `unprompted`; then the request completed | the daemon's `supervise: a turn ended` for the implementer with `refused` true and `sequence` 1000 (`receipt`); for 33 s after the report, the grace for a turn's activity report (13 s) and the 20 s of a sweep after it, no adoption for the tester's task and no request carrying it (`sent-on-report`), and at least two hold records (`hold-stands`); the report's answer 200 with `failed` false (`receipt`); the tester's task still pending and undelivered (`sent-on-report`) and the stream still open (`stream-open`); once the request completes, the tester's task adopted and at its stand-in, each within 20 s (`sent-after-end`); and, as the check ends, no file of the evidence directory holding the boot token (`token-leak`) |
| `stale-plugin-wait-holds-nothing` | A, B and C, real panes idle after their warm-up tasks; the implementer given the operator's task, whose request its stand-in keeps open; once the tester is ready and the hold record is read, the daemon stopped with every pane running, A's process group ended, the recorded plugin contract of the implementer, B and C written to the contract below this daemon's, at or above its floor, with the store's `PutClaim`, the state an upgrade leaves, while the tester stays on this daemon's; the daemon booted again over the same store, API port and worker-stream socket, with `worker_wakes_per_minute` 1 and `worker_wake_burst` 1, which make the refresh gate one credit and the launch pacer one wake a minute, and with its sweep every 10 s, the interval the daemon already lets its rigs set; then, once a refresh relaunch is parked, the request completed | the second boot's `supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end` for the implementer (`relaunch-waits`); `GET /legion/v1/state`'s `wakesWaiting` listing a `plugin-refresh` wake of B or C due 40 s or more after the read within 90 s of the second boot, and a `supervise: the stale-plugin refresh gate is full; these claims are left to a later sweep` of that boot, both printed (`gate-full`); the tester's task still unsent (`sent-in-turn`) and the stream still open (`stream-open`); after the turn's end, `supervise: this claim's stale-plugin relaunch reached the refresh gate with no credit of its own and the gate is full; its relaunch waits for the next sweep` for the implementer (`gate-refuses`); the tester's task adopted within 20 s of that end (`sent-after-end`); at that read the parked wake still listed and due after it, and the implementer at its generation, launched no more (`wake-waits`); and the task at the tester's stand-in within the same 20 s (`sent-after-end`) |

The third check's gate is held by nothing but a real stale claim's relaunch: the second boot's refresh pass posts the implementer, in its turn, with no credit, admits one of B and C, whose relaunch runs at once on the pacer's fresh bucket, and refuses the other; that pass runs before the runtime's first observation, which then reports A's process gone, and A's relaunch, a launch the gate does not bound, takes the pacer's next turn, a minute or more ahead; at a later sweep the gate admits the other of B and C, whose relaunch parks behind A's, due two minutes or more after the boot, holding the gate's one credit.
A's ended process is what puts that parked wake far enough ahead: were it first in line, its due moment would be the pacer's next interval plus up to a minute of jitter counted from the first relaunch's turn, while the moment it joins waits on how long the first relaunch's old process takes to end.
The implementer's own activity report is refused for its contract, so the tester's adoption waits out the 13 s grace for that report before the sweep that sends it, inside the 20 s.

## Negative controls

Each control is one change of the product code in a disposable copy, applied alone, against which the named check must reach and fail its named assertion.

| control | the one change | check and assertion it must fail at |
| :--- | :--- | :--- |
| 5 | `internal/daemon/supervisor.go`'s `claimInTurn` also counts the implementer's pending stale-plugin refresh after its stream turn ended | `stale-plugin-wait-holds-nothing` at `sent-after-end`: the tester waits for the stale relaunch instead of being sent |
| 6 | `internal/supervise/machine.go`'s `ClaimView.InTurn`, the rule `claimInTurn` runs, ignores `StateWorking`, its send-in-flight rule unchanged | `refused-loop-holds` at `sent-in-turn`: the tester's task is sent once the tester is ready, while the implementer's turn, whose request is refused and retried, still runs |
| 7 | `internal/supervise/turnoutcome.go`'s `turnOutcome` calls `turnEnded(m, ctx, ev)` when `r.Refused && !r.Unprompted` | `legacy-refused-report-holds` at `sent-on-report`: the tester's task is sent on the report, before the turn's actual stream end; the check reads the report's answer only after that watch, since such a change moves the claim out of working in a row whose ends name failed alone, and the route answers that decision's error |

## What stands in, and the evidence

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is the REST stand-in the whole-daemon drivers share, Dispatch is their board (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), Envoy's listener is the package's `noticeListener`, the two Apps' tokens are placeholders, and each pane's provider is a stand-in.
The issues, their claims, their slots and the task each claim's start left pending are seeded through the store, as every daemon test seeds its fixture, and so are the third check's older plugin contracts, written while the daemon is stopped.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream, its timers, its wake pacing and its refresh gate, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones, and so are the agents, the shim's adoption and the jj it runs.
`TURN_HOLD_DELIVERY_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, each pane's output and the driver's output, and no boot token: the second check reads every file of it for the one it posts, and prints only the file it read the token from.
The run's work directory, the driver binary and the clones among it, is under `TMPDIR` too, since a pod's own disk is small and its `TMPDIR` names the issue's volume, and each pane's workspace is in the daemon's state directory, which the driver makes as short as a unix socket's path needs.
