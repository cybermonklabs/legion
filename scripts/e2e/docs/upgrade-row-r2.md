# upgrade-row-r2.ts

- `upgrade-row-r2.ts`

  the R2 cases of [`upgrade-row.sh`](./upgrade-row.md), on real Claude Code with this checkout's claude-envoy and no daemon.
  T, B0, B1, B2 and B3: a person's Send written before a restart, its write receipt and whether it is handed over again.
  TW, TL, TG, VB and VG: a person's Send no restart decides, what Dispatch stores of it and what the card's own rule reads over that, in a terminal session whose mod polls no more for a while, once its session has ended for good, and beside a released bridge that holds it behind a held turn ([A Send no restart decides](#a-send-no-restart-decides)).
  Its subcommands run a case's Dispatch proxy (`dispatch-proxy`), watch Dispatch's record of a Send (`watch-attempt`), read it once (`snapshot`) and sample the case's processes (`sample-procs`), and it exports the gates `upgrade-row.ts read` judges those Sends by.
  Manual, never CI: it runs in a build Job, as `upgrade-row.sh` does.

```sh
UPGRADE_ROW_CASES=T,B0,B1,B2,B3 UPGRADE_ROW_PIN=2.1.311 UPGRADE_ROW_OLD_ROOT=<checkout of main's merge base> \
  UPGRADE_ROW_TMUX_SRC=<tmux sources> \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/upgrade-row.sh     # → "upgrade row: B0/A0 PASS, …, T/restart PASS", exit 0

UPGRADE_ROW_CASES=TW,TL,TG,VB,VG UPGRADE_ROW_PIN=2.1.311 UPGRADE_ROW_OLD_ROOT=<checkout of legion-v30.48.0> \
  UPGRADE_ROW_TMUX_SRC=<tmux sources> \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/upgrade-row.sh     # → "upgrade row: TW/A0 PASS, TW/A PASS, TW/W PASS, …, VG/session PASS", exit 0
```

T, TW, TL and TG need no `UPGRADE_ROW_OLD_ROOT`; B0, B1, B2, B3, VB and VG need a checkout whose `claude-bridge` takes no receipts and names no attempt rows, which the run checks by its sources naming neither `LEGION_CLAUDE_INBOX_RECEIPTS` nor `LEGION_CLAUDE_INBOX_ATTEMPT_ROWS`.
Every released bridge is one, `legion-v30.48.0`'s among them, and so is `main`'s merge base.
Run each case on both pins, 2.1.310 and 2.1.311.
In a build Job the old checkout goes in as the second ref, as [`upgrade-row.md`](./upgrade-row.md#in-a-build-job) says, here `--second-ref <legion-v30.48.0's commit>` with only the tmux sources as an input.
TG and VG end their session for real, so the run gives its listener and Dispatch short session windows when it runs either of them, and refuses to run a daemon case beside them, whose server beats too seldom for those windows.
TW and TL start Claude Code under a holder shell in the pane, `sh -c '"$@"; exit "$?"'`, which runs it as a child and waits: tmux sends SIGCONT to a pane's own process that a SIGSTOP stopped (all stops but SIGTTIN's and SIGTTOU's), and a shell with no job control never reports its child's stop, so Claude Code stays stopped under it.
Each case reads the stop back (state `T` in `/proc`) and fails at the stop where it does not hold.

## The cases

| case | the session | the Send judged | gate |
| :--- | :--- | :--- | :--- |
| T | Claude Code interactive in a tmux pane of the case's own, with this checkout's claude-envoy as a terminal session loads it: the mod from the plugin's directory (`--plugin-dir`), the server from an MCP config, and no Legion inbox | S1, sent while S0's turn is held at the stand-in, so the mod writes it as a row of that turn under Claude Code's own id | receipt |
| B0 | the `claude-bridge` of `UPGRADE_ROW_OLD_ROOT` over `claude -p` in stream-json, with this checkout's claude-envoy, no daemon, and a fifo the driver holds open as the bridge's stdin | A0, sent while the session is idle, so the bridge writes it at once, answers its line taken, and the model answers it, before the restart: the row of decisions 367 and 368 | receipt |
| B1 | as B0 | S2, written by the bridge, its turn still held at the stand-in when the restart comes; a second restart follows | one run |
| B2 | as B1, with one restart | S2, as in B1; and S3, sent behind S2's held turn, which the bridge holds for its next step and never writes before the restart: the row of decision 361 | one run (S2), cannot-tell (S3) |
| B3 | as B0 until the restart, which starts this checkout's `claude-bridge`, which takes receipts, in place of the old one | S1, sent while the session is idle, so the old bridge writes it at once and the model answers it; the plugin takes its row by its words and saves its write, and the restart comes while the case's Dispatch proxy holds its write receipt: the upgrade from a released bridge to this checkout's, the row of decision 385 | receipt |

No released bridge takes receipts or names attempt rows (`LEGION_CLAUDE_INBOX_ATTEMPT_ROWS`), and the run refuses a root whose bridge names them, as an `attempt` pane writes each line under its attempt's own id.
So in each B case the plugin writes each line under its message's tag (`InboxRows` `message`, `packages/claude-envoy/src/legion-inbox.ts`) and syncs rows itself.
B0 to B3 run Claude Code in the case's own working directory, as the other cases do.
The bridge writes each line to Claude Code under an id of its own, as every released bridge does, so no row of the transcript names the message: the plugin takes a Send's row by its words once the bridge answers the line taken, and that row's sync posts the receipt (`paneWordsTake`, `packages/claude-envoy/src/user-turn-router.ts`).
A Send handed over that no row was taken for by the restart gets a final cannot-tell (`unguarded`, `packages/claude-envoy/src/attempt-record.ts`), which hands nothing over again.
Each case sends an anchor after the restart (A1), and T one before it too (A0), each judged by the ordinary gates; S0, whose turn is held, is judged by the one-run gate.
B1, B2 and B3 send no anchor before the restart: what a Send the old bridge wrote before the restart comes to after it is the case's own judged Send.

B0's restart waits up to a minute for Dispatch to hold A0's write receipt: A0's row lands before the model's request, so before the restart, but whether the plugin has taken it by the kill is a race (about 0.7 s from the row to the kill in a run with no wait), and a kill before the take gives a cannot-tell in place of the receipt.
B2's S3 is the cut of decision 361, a restart after the hand-over and before the Send's row lands: the plugin accepted S3 and handed it over, and the old bridge holds its line for a step that S2's held turn never reaches, so the line dies with that bridge.
R2's "still reaches it, once" governs a Send known not taken; S3 is known neither way, so R3's cannot-tell is its outcome, and the person can send it again.

B3 stages that upgrade by fact, not by a wait: the restart comes once the proxy holds S1's write-receipt post, so the plugin has saved S1's write and its receipt has not reached Dispatch.
After the restart the plugin restores S1's record, written, beside a bridge that takes receipts, which posts its receipt with no take of that bridge's, as the plugin's own sync made the row durable (`take_confirmed`, `packages/claude-envoy/src/user-turn-state.ts`); that bridge never took S1, as the old one did.
A bridge of this checkout's that does not come back live after the restart's `--resume` stops B3 short, and the case reads `UNSTAGED` as a stopped case does ([`lib/upgrade-row-case.md`](./lib/upgrade-row-case.md)); that is a defect of the upgrade, not a fault of the rig, so it is reported, not run again.
B3's control, a patch kept with the matrix's legacy rig controls outside this repository, saves no `take_confirmed` beside a written record, so the receipt waits for a take that never comes and never posts.

## The fault and the restart

Each case's claude-envoy reaches Dispatch through a proxy of the case's own (`dispatch-proxy`, over [`lib/served-rows-dispatch-proxy.ts`](../lib/served-rows-dispatch-proxy.ts)), which `DISPATCH_URL` and the case's `envoy.json` name.
In T and B3 its control port holds every write-receipt post (`POST /api/v2/messages/<id>/deliveries/<n>/write-receipts`) at the request from before S1 until the restart, which closes each held connection unanswered, so none of them reaches Dispatch, and ends the hold.
claude-envoy saves a write before it posts its receipt (`packages/claude-envoy/src/attempt-record.ts`), so a held post marks a restart between the saved write and the post.

A restart kills Claude Code (T) or the bridge (B0 to B3) and every process below it, the claude-envoy server among them, each held to the pid and start the case recorded (the pane's process, which tmux runs with no shell; `start_process`).
It then starts it again with `--resume <session>` on the same `CLAUDE_CONFIG_DIR` and MCP config, so on the same plugin data (`<config>/envoy-plugin-data`) and turn file; in B3 the bridge it starts is this checkout's (`legion claude-bridge` of the head's build) in place of the old one.

## What it asserts

Every gated Send but B2's S3 makes the one-run claim: it reached the model exactly once, so the transcript holds exactly one user row of it, its own body, from before the first restart, and none after it nor after a later one, since Claude Code writes a row of each input it takes.
S3 claims never twice in its strictest form: no row of it at all.
The anchors make it through the ordinary gates' LOST (no model request) and TWICE (more than one model request or transcript row).

| gate | judged on |
| :--- | :--- |
| one run (T/S0, B1/S2, B2/S2) | the one-run claim alone: whether S2 gets its receipt or a cannot-tell turns on whether the plugin took S2's row before the kill, which the rig does not stage, and neither hands S2 over again |
| receipt (T/S1, B0/A0, B3/S1) | Dispatch holds one attempt, its `write_receipt` `written`; Dispatch's log (`logs/dispatch.log`) holds exactly one write-receipt post of it answered 2xx, for T/S1 and B3/S1 after the restart, and no reply post; the one-run claim |
| cannot-tell (B2/S3) | Dispatch's log holds exactly one reply post of it answered 2xx, and an attempt's record carries the cannot-tell reply's reason (`transcript_unread`); no attempt holds a written receipt and the log no receipt post; never twice: no transcript row of it at all |
| staging | the session came back live after the first restart; for T/S1 and B3/S1 the proxy held a write-receipt post of S1 before it; for B2/S3 Dispatch's log holds an accept of S3 answered 2xx (`POST /api/v1/messages/<id>/deliveries/<n>/accept`), the driver saw the old bridge's line holding S3 for its next step (`queued.json`), and Claude Code had written no row of S3, each before the kill; else the Send reads UNSTAGED |
| `<case>/restart` | each restart the case stages (two in B1, one in T, B0, B2 and B3) came back live at the listener, advertising `steer`, and in Dispatch, on the same session |

In T, B0, B1, B2 and B3 no claude-envoy log decides a verdict, and no model request decides one of the gates above: a resumed conversation can put a row from before the restart in one user message with a later input, so only the transcript's rows tell a second hand-over; the table still lists each Send's model requests.
An anchor's model requests still count: T's A0 is answered before the restart, and A1 is the later input itself, so a joined user message adds a request of neither.
Whether and when an accept or a reply came is read from Dispatch's log, not its record, which leaves `accepted_at` and `reply_id` empty even where the accept or the reply landed; the record does keep a reply's `reply_reason`.

S2's row in B1 and B2 also gives the kill's gap after S2's first transcript row, against claude-envoy's wait for a Send's row (`ROW_SYNC_WAIT_MS`, 10 s at the final core): the bridge answers S2's line taken as Claude Code writes that row, which starts the wait, and the R2 rows' control, a patch kept with the matrix's legacy rig controls outside this repository, fails S2's one run only where the kill comes inside it, so a control S2 passes past it reads as a pass on timing.

## A Send no restart decides

| case | the session | the Send judged | gate |
| :--- | :--- | :--- | :--- |
| TW | as T, with no restart, Claude Code under a holder shell and the receipt fault armed: once A0 is answered, A is sent, and once the case's proxy holds A's write receipt and the model has answered A, Claude Code is stopped by its exact pid (`freeze_if … STOP`), and the driver waits past the mod's held poll (`MOD_POLL_HOLD_MS`, 5 s), so that poll has answered empty and no new one comes, while the claude-envoy server below Claude Code runs on | W, sent then: a terminal session admits a person's Send only once it has read the mod's state (`admitTerminal`, a `session.state` request of 1 s), so each offer fails there, before the accept, and the frame comes again after the listener's nak delay; 28 s after W, past the third offer and inside Dispatch's minute of a first accept, Claude Code is continued by the same pid, the receipt fault ends, sending A's held receipt on and holding no later one, and the next offer of W goes on. A, accepted, handed over and written before the stop | held off (W), kept (A) |
| TL | as TW without A | W, as in TW, with Claude Code held stopped 90 s after W, past Dispatch's minute of a first accept (`DeliveryAcceptWindow`); a terminal session states no late reason, so once Claude Code continues Dispatch refuses the next offer's accept as stale (`ACCEPT_STALE`) and the plugin shows W to Claude Code as a card | late |
| TG | as T, with no restart and the receipt fault armed | S, sent while the session is idle, which the mod writes and the model answers; once the case's proxy holds S's write receipt, Claude Code is killed by its exact pid with the server below it: after the hand-over, before any receipt reaches Dispatch | gone |
| VG | as B0, with no restart and the receipt fault armed | S, as in TG, written by the released bridge and taken by its words; that bridge is killed with Claude Code and the server below it | gone |
| VB | as B0, with no restart | B, sent while F's turn is held at the stand-in, so the released bridge holds B's line for its next step, with F held on past B's bound, so B's cannot-tell posts while B's write to the bridge is still open; then F is released, the bridge writes B and answers it taken, and the plugin's write receipt of B is held at the case's proxy, sent on alone, and read as Dispatch stores it before any later receipt lands | bound |

| gate | judged on |
| :--- | :--- |
| held off (TW/W) | staged where W went more than 5 s after the stop, and Claude Code stayed stopped and the server alive from W to the continue (`procs.jsonl`); the server's relay logged at least three offers of W whose admission read of the mod's state was not sent (its stderr: each `frame <n> waits for Claude Code's mod` line whose cause names `session.state was not sent`, or, from a server that writes none, each `consumer delivery: frame <n> failed` line whose cause names it); until the continue Dispatch's log holds no accept and no handoff record of W, and no read stores an accept, a write receipt, a handoff record, an expiry, a hold, a reply or its reason, a withdrawal or a failure; the stopped read, the session listed, reads `sent` with no line by the card's rule, which the card draws as "Sent to …"; no model request carried W while Claude Code was stopped; after the continue Dispatch's log holds one accept of W in all, one model request carries it, one transcript row is its own, its latest attempt holds `write_receipt` `written`, its receipt posts once answered 2xx, and no reply posts |
| kept (TW/A) | staged as held off, and where the proxy held a write receipt of A before the stop; the stopped read, the session listed, holds `handoff` `recorded` with a `handed_over_at`, `write_receipt` `pending` and no expiry, hold, reply, withdrawal, reply reason or failure, and the card's rule reads `pending` with the waiting line, "Waiting for the session to confirm a transcript write or store a reply."; after the continue A's latest attempt holds `write_receipt` `written`, and one model request carried A |
| late (TL/W) | staged as held off, and where Claude Code continued more than a minute after W; the server's relay logged at least three offers of W whose admission read was not sent; Dispatch's log holds no accept of W answered 2xx, an accept after the continue that Dispatch refused (409), and no handoff record; no model request carried W while Claude Code was stopped, and one did after; W has one transcript row, a card of it (the Send's token inside the card, not its own body), and not the notice of a frame the session was not shown (`message not shown`); the read once the session was quiet after the card, the session listed, stores none of an accept, a write receipt, a handoff record, an expiry, a hold, a reply or its reason, a withdrawal or a failure, and the card's rule reads `sent` with no line, "Sent to …"; no reply posts |
| gone (TG/S, VG/S) | staged where the proxy held a write receipt of S before the end and no receipt of S reached Dispatch; the read past the gone deadline holds `handoff` `recorded` with `handed_over_at` before the end, the session is gone from Dispatch's list, and the card's rule reads `pending` with the undecided input's held line, "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.", never "Not delivered"; the read holds `write_receipt` `pending` with no expiry, reply, withdrawal or failure |
| bound (VB/B) | staged where the bridge held B for its next step before F's release and Claude Code wrote no row of B before that release; UNSTAGED where the bridge answered B not taken; else one cannot-tell reply posts at least 30 s after the accept and before F's release, and an attempt carries `transcript_unread`; then a write receipt of B whose body carries `taken.reason` `row_unsaved` posts, answered 2xx; the read once Dispatch stored it holds `write_receipt` `taken` with that reason, and the card's rule reads `taken` with "Taken by the session; its transcript record is not saved yet. It was not sent again."; one model request carries B, and at most one row holds its words |
| `<case>/session` | for TG and VG: the listener and Dispatch ran with one gone horizon under an hour, read from each one's environment (`session-windows.json`), and Dispatch stopped listing the session within twice that horizon and 15 s of the end; for TW, TL and VB nothing |

The card's rule is `attemptOutcome` and `attemptLines` of `packages/dispatch/web/src/features/conversation/attempt-outcome.ts`, which `upgrade-row.ts read` imports, applied to a read of Dispatch's stored attempt, with the session gone where Dispatch's list of sessions (`GET /api/v1/agents`) no longer names it, which is how the card itself learns it.
The rig runs no browser, so these gates read the line the card's rule gives, not a drawn card; a run in which the module cannot be imported fails each of them.
Reads are taken through the case: `watch-attempt` records each change of the Send's latest attempt every 100 ms, and Dispatch's list every second, and `snapshot` reads both at a named point, the stopped read (TW, TL), the late read once the session is quiet after W's card (TL), the gone read (TG, VG) and the taken read (VB).

TG and VG end their session for real, so Dispatch itself decides that it is gone and runs its gone deadline: the listener and Dispatch run with `ENVOY_SESSION_LIVE_WINDOW=10s` and `ENVOY_SESSION_GONE_HORIZON=30s`, and the listener with `ENVOY_SESSION_REAP_INTERVAL=1s`, the windows [`claude-served-rows.sh`](./claude-served-rows.md) gives them, while every R2 case's server beats every second (`ENVOY_HEARTBEAT_MS`).
A daemon's pane beats every 90 s, so the run refuses a daemon case beside these.
The gone read comes twice the horizon and 15 s after the end.

The listener's nak delay doubles from a second with each offer, so in 28 s the stopped mod's admission read fails W about five times, past the third offer, at which a relay that counts each such failure against the frame gives it up and shows the session only the notice of a frame not shown; in 90 s it fails about seven times.
A tmux session shows that notice through the mod (`session.message`, 30 s), so where Claude Code stays stopped past it, the notice is shown to nobody and the frame goes back to the stream, to be offered again once Claude Code continues: TL's card turns on Dispatch's minute, not on whether the relay counts the offers, while TW, continued inside the notice's 30 s, loses W where the relay gives it up.
The released bridge answers a written line not taken only where the step ends before Claude Code echoes it, which no rig of the driver's chooses, so VB reads which branch happened from the not-taken words the plugin's relay logs.

## Evidence

Under `UPGRADE_ROW_EVIDENCE`, each R2 case's `case-<name>/` holds `case.json`, `sends/`, `dispatch-proxy.jsonl` (every write request through the proxy), `restart.json` (each restart's kill, what the hold held then, and the resume), `killed.txt`, `plugin-data-before-restart-<n>/`, `plugin-data/`, `transcript.jsonl`, `dispatch-thread.json`, `mcp.json.txt` and `plugin-stderr-<pid>.log`.
T adds `terminal.log`, the pane's output; B0 to B3 add `bridge.log`, both bridges' stdout and stderr in B3, and B2 `queued.json`.
TW, TL and TG keep T's files but `restart.json` and `plugin-data-before-restart-<n>/`, and VB and VG B0's but those, and each adds `facts.json` (what the driver recorded: the stop, the Send, the continue, the end, when Dispatch stopped listing the session, the proxy's hold of A's receipt, the bridge's hold and F's release), `watch/attempt-<label>.jsonl`, each `snapshot-<label>-<point>.json`, and in TW and TL `procs.jsonl`, the samples of Claude Code and the server.
VB and VG also keep `claude-stream.jsonl`, Claude Code's stream-json output as the bridge read it, copied by a wrapper that execs Claude Code: its replayed user rows, command rows and results say which of them ended a Send's step.
Where a case ends its session, the evidence's root holds `session-windows.json`, the windows the listener and Dispatch each ran with.
