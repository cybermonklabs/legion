# long-hold-told.sh

- `long-hold-told.sh`

  a phase task held behind another claim's turn for more than ten minutes is told to its issue's architect once, and a shorter hold to nobody, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with four real `omp --mode rpc` panes over two issues under the real `legion worker-shim`, each carrying this checkout's two plugins, working a jj workspace of a clone the driver makes, and answered by a model stand-in of the driver's own, and each adoption made by the pane's own shim over its worker stream:
  a hold of three minutes writes no Warn line and tells the architect nothing;
  a hold of more than ten minutes, by the daemon's real clock, writes one Warn line and one `worker-stalled` notice while the turn that holds the task still runs, and no more however many decisions hold the task after.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git` and the worker image's `jj`; no cluster and no tmux, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run it

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/long-hold-told.sh     # → "long hold told e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml -f script=long-hold-told                       # the same run on a GitHub-hosted runner
```

The live proof of how the daemon tells of a phase task that waits for another claim of its issue: such a task waits while a turn of that claim runs, and once one hold has lasted more than ten minutes, the next decision that holds the task writes one Warn line and has the issue's architect told one `worker-stalled` notice, each naming the held claim, its task and the claim in the turn, once for the hold however long it then lasts.
A hold that ends before ten minutes tells nobody.
It runs on any Linux host with `go`, `git`, the worker image's `jj` (`packages/daemon/docker/worker.Dockerfile`'s `ARG JJ_TOOL`, which `e2e.yaml` installs with `.github/actions/install-jj`: the adoption's freshness check reads jj's debug output), `awk`, `tar`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no kube context and no tmux, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run it.
`LEGION_OMP_PATH` and `LEGION_TEST_PG_DSN` are required and mean what they mean for [`provider-error-retry.sh`](./provider-error-retry.md#provider-error-retrysh), the DSN's host must be loopback as it must there, and the broker is the run's own.
The four checks of the run are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, as for [`adoption-delivery.sh`](./adoption-delivery.md#adoption-deliverysh), and its `driver` check builds `TestALongHoldTellsTheArchitectOnceLive` (`internal/daemon/long_hold_told_live_test.go`, `-tags e2e`); its `proof` check runs the two checks below, under a 35-minute deadline, each a subtest of its own printing what it drove and what it read back between its own `== <name>` and `ok <name>`.
A check that fails prints `FAIL <name> at <assertion>` in place of its `ok` line, naming the assertion it failed at where it names one, and the check after it still runs, so a negative control of one check reads that check's own failure; the test then fails, and so does the run.

## How long it takes

The whole job took 18 min 45 s measured on a GitHub-hosted runner, the proof 825 s of it; its row in `.github/e2e-scripts.json` gives it 40 minutes.
Four panes each start Oh My Pi once, each tester's pane only once its check has the implementer in a turn, and the two checks hold their testers' tasks for three minutes and for more than ten, by the real clock.

## The run

The driver boots the whole daemon through `run`, the function `legion start` calls, over the harness it shares with [`adoption-delivery.sh`](./adoption-delivery.md#adoption-deliverysh) and [`turn-hold-delivery.sh`](./turn-hold-delivery.md#turn-hold-deliverysh) (`adoptionProof`, in `internal/daemon/live_agent_proof_test.go`).
It seeds two issues, each its own tree holding an admission slot, which the fixture's `admission_cap` of 4 covers, and prints it; `worker_boot_timeout_seconds` is 20 minutes, since the second check's tester's launch waits for the first check to end.
The daemon's clock is the real one, and `worker_background_hours` is the configuration's default, 4 hours, so the notice of a turn that holds a task past that bound cannot come.
Each issue is in `testing`: its tester is seeded mid-launch holding that phase's task, and its implementer mid-launch holding a warm-up task of no phase.
No pull request is recorded for either issue.
Each worker is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's own local runtime (`internal/daemon/localruntime_live_test.go`), with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own.
Each issue's roles work one jj workspace of a clone the driver makes, as a pod's do, and the runtime has the pane's own shim adopt the working copy over the claim's worker stream (`adoptWithin`), as the tmux runtime does.
Each tester's launch is held at its start (the runtime's `gate`) until its check has the implementer in a turn, so the tester reports ready while that turn runs, and the phase task its seed left pending is held: the daemon writes `supervise: a claim of this issue is in a turn; the phase task waits rather than adopt or start the working copy they share` with `claim` the tester's and `inTurn` the implementer's, which this page calls the hold record, at each decision that holds the task, as each of the local runtime's observations of the tester, every 2 s, makes one.
The daemon times the hold from the first decision that holds the task, so each check's clock runs from the first hold record.
What stands in is each pane's model endpoint, one Anthropic Messages stand-in per claim that answers a turn with text until a check holds the turns that carry a word, and the two Apps' tokens, whose leases carry the bot identity the adoption sets as the working copy's author.
Each pane's operator overlay sets `retry.enabled: false`, so the host walks no fallback chain of its own.

## The stream that keeps a turn running

Each check keeps the implementer's turn running past Oh My Pi's wait for a stream's next event: its stand-in answers the turn's request with a valid Anthropic stream, `message_start`, then a `ping` event every 15 s, until the check ends the turn with the rest of a message of one text block.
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
The second check keeps its request open longer than the 11 minutes measured, from before its tester is ready until two decisions after the ten minutes, so each of its reads that relies on the stream reads it open there and then.

## The checks

| check | driven by | read back as |
| :--- | :--- | :--- |
| `short-hold-quiet` | the implementer, once it has answered its warm-up task, given the operator's task, whose request its stand-in keeps open; once the tester is ready and the hold record is read, that request kept open for three minutes by the clock from the first hold record, and then completed | every 15 s for the three minutes, the stream still open (`stream-open`), the tester's task still pending and undelivered, with no adoption for it and no request carrying it at its stand-in (`sent-in-turn`), and no `supervise: a phase task has waited more than 10 minutes behind another claim of its issue in a turn; the issue's architect is told` for the issue and no `worker-stalled` notice to its architect whose reason is a hold's (`early-told`); at the three minutes, the stream still open (`stream-open`) and the store's last turn of the implementer still the one that started, with no end after its start (`no-turn-end`); once the request completes, the tester's task adopted and at its stand-in, each within 20 s (`sent-after-end`), and 3 s later still no such line and no such notice (`early-told`) |
| `long-hold-told` | the implementer given the operator's task as in `short-hold-quiet`; that request kept open until more than ten minutes have passed since the first hold record and two more decisions have held the tester's task, and then completed | the same watch every 15 s until ten minutes have passed since the first hold record (`stream-open`, `sent-in-turn`, `early-told`); within 20 s of the ten minutes, the daemon's Warn line `supervise: a phase task has waited more than 10 minutes behind another claim of its issue in a turn; the issue's architect is told` with `claim` the tester's, `holder` the implementer's, `heldBy` `turn` and `delivery` the tester's task (`warn`), written more than ten minutes after the first hold record (`early-told`); within 50 s of the line, the outbox's 30 s sweep and 20 s more, a `worker-stalled` notice to the issue's architect whose reason names the tester, `its testing task <id>` and the implementer in a turn (`notice`); at that read exactly one such line and one such notice (`told-once`), the stream still open (`stream-open`), the store's last turn of the implementer still the one that started, with no end after its start (`no-turn-end`), and the tester's task still pending and undelivered (`sent-in-turn`); at least two more hold records within 40 s (`hold-stands`), and then still one line and one notice (`told-once`), the task still pending (`sent-in-turn`) and the stream open (`stream-open`); once the request completes, the tester's task adopted and at its stand-in, each within 20 s (`sent-after-end`), and 3 s later still one line and one notice (`told-once`) |

A Warn line is early by its own moment, within ten minutes of the first hold record.
A notice carries no moment of its own, so the watch counts it only at a read that ended within the ten minutes, where any notice is early.

## Negative controls

Each control is one change of the product code in a disposable copy, applied alone, against which the named check must reach and fail its named assertion.
Controls 8 to 10 run on the same real ten-minute bound as the check; control 11's bound is early by design.

| control | the one change | check and assertion it must fail at |
| :--- | :--- | :--- |
| 8 | `internal/supervise/delivery.go`'s `heldBehindIssue` without its Warn call | `long-hold-told` at `warn`: no Warn line within 20 s of the hold passing ten minutes, while the hold and its notice go on as before |
| 9 | `heldBehindIssue` without its call of `IssueHoldReached` | `long-hold-told` at `notice`: the Warn line is written, and no notice of the hold reaches the architect within 50 s of it |
| 10 | `heldBehindIssue` without its `h.told` suppression, so it tells at every decision past the bound | `long-hold-told` at `told-once`: the decisions after the first that hold the task write the line again and tell the architect again |
| 11 | `issueHoldTold` one minute in place of ten | `short-hold-quiet` at `early-told`: the line and the notice come one minute into a three-minute hold, which the watch reads within 15 s |

## What stands in, and the evidence

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is the REST stand-in the whole-daemon drivers share, Dispatch is their board (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), Envoy's listener is the package's `noticeListener`, which reads each notice the daemon publishes to the issue's architect, the two Apps' tokens are placeholders, and each pane's provider is a stand-in.
The issues, their claims, their slots and the task each claim's start left pending are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream and its timers, the daemon's real clock, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones, and so are the agents, the shim's adoption and the jj it runs.
`LONG_HOLD_TOLD_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, each pane's output and the driver's output.
The run's work directory, the driver binary and the clones among it, is under `TMPDIR` too, since a pod's own disk is small and its `TMPDIR` names the issue's volume, and each pane's workspace is in the daemon's state directory, which the driver makes as short as a unix socket's path needs.
