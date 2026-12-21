# upgrade-row-r2.ts

- `upgrade-row-r2.ts`

  the R2 cases of [`upgrade-row.sh`](./upgrade-row.md), T, B0, B1, B2 and B3: a person's Send written before a restart, its write receipt and whether it is handed over again, on real Claude Code with this checkout's claude-envoy and no daemon.
  Its subcommand runs a case's Dispatch proxy (`dispatch-proxy`), and it exports the gates `upgrade-row.ts read` judges those Sends by.
  Manual, never CI: it runs in a build Job, as `upgrade-row.sh` does.

```sh
UPGRADE_ROW_CASES=T,B0,B1,B2,B3 UPGRADE_ROW_PIN=2.1.311 UPGRADE_ROW_OLD_ROOT=<checkout of main's merge base> \
  UPGRADE_ROW_TMUX_SRC=<tmux sources> \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/upgrade-row.sh     # → "upgrade row: B0/A0 PASS, …, T/restart PASS", exit 0
```

T needs no `UPGRADE_ROW_OLD_ROOT`; B0, B1, B2 and B3 need a checkout whose `claude-bridge` takes no receipts and names no attempt rows, which the run checks by its sources naming neither `LEGION_CLAUDE_INBOX_RECEIPTS` nor `LEGION_CLAUDE_INBOX_ATTEMPT_ROWS`.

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

No claude-envoy log decides a verdict, and no model request decides one of the gates above: a resumed conversation can put a row from before the restart in one user message with a later input, so only the transcript's rows tell a second hand-over; the table still lists each Send's model requests.
An anchor's model requests still count: T's A0 is answered before the restart, and A1 is the later input itself, so a joined user message adds a request of neither.
Whether and when an accept or a reply came is read from Dispatch's log, not its record, which leaves `accepted_at` and `reply_id` empty even where the accept or the reply landed; the record does keep a reply's `reply_reason`.

S2's row in B1 and B2 also gives the kill's gap after S2's first transcript row, against claude-envoy's wait for a Send's row (`ROW_SYNC_WAIT_MS`, 10 s at the final core): the bridge answers S2's line taken as Claude Code writes that row, which starts the wait, and the R2 rows' control, a patch kept with the matrix's legacy rig controls outside this repository, fails S2's one run only where the kill comes inside it, so a control S2 passes past it reads as a pass on timing.

## Evidence

Under `UPGRADE_ROW_EVIDENCE`, each R2 case's `case-<name>/` holds `case.json`, `sends/`, `dispatch-proxy.jsonl` (every write request through the proxy), `restart.json` (each restart's kill, what the hold held then, and the resume), `killed.txt`, `plugin-data-before-restart-<n>/`, `plugin-data/`, `transcript.jsonl`, `dispatch-thread.json`, `mcp.json.txt` and `plugin-stderr-<pid>.log`.
T adds `terminal.log`, the pane's output; B0 to B3 add `bridge.log`, both bridges' stdout and stderr in B3, and B2 `queued.json`.
