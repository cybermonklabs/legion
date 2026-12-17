# claude-served-rows.sh

The served stack's rows of the Claude Code bridge: real Claude Code under the release `legion claude-bridge`, Dispatch's live view in Chromium, and the faults each row needs.
Manual, never CI: it builds the whole stack, fetches Claude Code and drives Chromium, so it runs in a build Job.

```sh
bash scripts/e2e/claude-served-rows.sh --out <dir> [--rows <row>[,<row>…]] [--pins 2.1.310,2.1.311] [--control <name>] [--no-dispatch-proxy]
```

## The stack

`claude-served-rows.sh` builds `legion`, the Envoy listener, Dispatch with its web app, natsd and claude-envoy from the checkout, and fetches Claude Code 2.1.310 and 2.1.311, the native `@anthropic-ai/claude-code-linux-x64` builds, each held to the registry's integrity and to its sha256.
It starts natsd, one Envoy listener on a port a keeper holds, and Dispatch, which serves its web app and trusts `X-Dispatch-User`, with dev-oidc-issuer as Dispatch's identity at the listener ([`lib/dispatch-identity.sh`](../lib/dispatch-identity.sh)).
Every session beats every second, reads live for 10 s after its last beat and gone 30 s after it, and Dispatch's gone deadline of an accepted Send, one hour in production, is that horizon.

`claude-served-rows.ts` runs the rows.
It serves a Messages stand-in as every session's `ANTHROPIC_BASE_URL`, which answers from the plan a row sets for a token in a request's newest user text (at once, held until released, a tool call, a background tool call, or an answer of many megabytes) and records when each answer's bytes enter the response stream, and which requests are of a turn Claude Code started by itself for a background task that ended (`taskNotice`: the newest user text holds `<task-notification>`).
It puts a TCP proxy in front of the session store, which forwards, closes every connection (the store stopped), or forwards nothing either way (the store blocked).
It opens Chromium (Playwright's own, or `SERVED_ROWS_CHROMIUM`) as the person on each session's live view; a script on the page records when it first drew each run token.

Each row starts sessions of its own.
A session's command line, environment and MCP document are what the head's daemon builds for a Claude Code implementer's pod launch: the shell copies [`claude-served-rows/launch_test.go.txt`](../claude-served-rows/launch_test.go.txt) into `packages/daemon/internal/runtime/sandbox` for one run, and its `TestServedRowsLaunch` writes the start command's environment (`launcherCommand`) and the agent command and MCP document `internal/claudelaunch` builds (`Layouts`, `MCPConfig`).
The pod is one that keeps its volume, since the stack runs no launcher whose committed save a default pod's bridge waits for.
Each launch keeps every variable as built but those that name a pod path or a cluster address, which name the session's own directory or the stack's service, and leaves out the daemon's turn reports, the launcher's session save and the installed leak check (`LEGION_DAEMON_URL`, `LEGION_BOOT_TOKEN_FILE`, `LEGION_CLAUDE_SESSION_ID`, `LEGION_GH_PATH`, `PUBLIC_LEAK_CHECK`, `LEGION_LEAK_CHECKER_MANIFEST_SHA256`); `rows/<row>-<pin>/launch-<session>-<generation>.json` lists, per launch, each variable it changed, added or kept.
The journal is in the session store as well as its local file (`OMP_SESSION_STORAGE=sql`), through the store proxy.

Each session's bridge and claude-envoy server reach Dispatch through a proxy of the session's own ([`lib/served-rows-dispatch-proxy.ts`](../lib/served-rows-dispatch-proxy.ts)), which `DISPATCH_URL` names: the server reads that variable before envoy.json's `serverUrl`.
The proxy passes bytes unchanged both ways, records each write request in `rows/<row>-<pin>/dispatch-<session>.jsonl` with the process that sent it, traced from the request's connection through `/proc/net/tcp` and each process's descriptors, and answers a request a row's rule matches as the rule says: refused with Dispatch's own error body, dropped with no answer, or held before or after Dispatch until the row releases it.
`--no-dispatch-proxy` runs every session with Dispatch's own address instead, so a row's outcome can be compared with and without the proxy; the run record's `run-start` line and `report.json` say which.

A session may carry a `Stop` hook of its project's settings that runs a set time, as a pod's Stop hooks wait on the daemon, and a `UserPromptSubmit` hook beside Legion's own that records each prompt it runs on and refuses, holds or slows a prompt holding words the row names.
A managed capture (`capture: "managed"`) runs the seam bridge with `SERVED_ROWS_MANAGED_DIR` naming managed settings that set `ANTHROPIC_BASE_URL`, since the run cannot write `/etc/claude-code`.
The driver stands where `legion worker-shim` stands: it holds the bridge's stdin open, keeps its frames, writes a prompt frame where a row needs a turn of the daemon's, and stamps each line of the bridge's stderr with the time it read it.
With no daemon, claude-envoy offers no `legion_phase_hook` tool, so the role plugin's `UserPromptSubmit` and `Stop` hooks fail at once ("Unsupported Envoy tool: legion_phase_hook", exit 1, which Claude Code takes as a non-blocking error), where a pod's hooks take as long as the daemon's answer.
The run record's `run-start` line names this departure, and each row says whether that timing matters to its claim (`hooks` in `report.json`, the last column of `report.md`).

A row whose fault is the bridge's own sync of its journal, of a rewrite of the journal, or of the transcript runs on the seam bridge in place of the release one: the `internal/claudebridge` test binary built with [`claude-served-rows/seams_test.go.txt`](../claude-served-rows/seams_test.go.txt) copied in for the build alone.
Its `TestServedRowsSeamBridge` runs the bridge as `legion claude-bridge` does, over the same command line and environment, and fails or holds those syncs as the row sets them through a control socket; each act is in the session's `seams.jsonl`, and the launch record names the seam.
A request that holds the rewrite seam also starts a rewrite of the journal at once, with the bridge's own holds (Config's `journalReady` seam gives the seam bridge the journal), so a row meets a rewrite in progress when it chooses, not when the journal's count of appends starts one.

## The held kit

[`lib/served-rows-held-kit.ts`](../lib/served-rows-held-kit.ts) holds the acts and readers c-held-status-view's rows share.
An agent's message goes through the Envoy listener with envoy-client's own send, and the relay's notice of a frame it gave up comes from a real give-up: an agent's message whose prompt the prompt hook refuses three times.
The claude-envoy server restarts while Claude Code and the bridge run on: the kit writes Claude Code's `mcp_reconnect` control request on its stdin, through a write end of that pipe opened by `/proc/<pid>/fd/0`, after it has killed the old server where a row kills it, at the bridge's settled or refused line before the server's acknowledgement, or while the server's reply post is held at the Dispatch proxy.
A Send's card is read on the Agents page, the session's row opened, and its Inbox thread at `/?item=agent:<id>`.
A session leaves the live list by a clean stop (its bridge's stdin closed), a suspension (its bridge sent SIGTERM, as the daemon stops a claim), or alone (its claude-envoy server stopped, so its beats stop while it runs), and resumes on the same session.
A transcript is cut back to a snapshot after a crash, as the crash rig's restore does.
Claude Code's own turn comes from a background Bash task whose description names the task's token, so the notice of its end, and with it the stand-in's plan for that turn, carries the token; the crash rig's `behind_own_turn` arrangement puts that turn ahead of the row's Sends.

## The rows

| row | check | what it asserts | control |
| :--- | :--- | :--- | :--- |
| `send-to-handoff` | c-output-durability, Send to handoff | 20 browser Sends, each once; from the click to the bridge's write of its line to Claude Code's stdin (decision 1(a)'s handoff record waited for first), the p90 is at most 1 s; accept to handoff, the handover record's time, the handoff record's wait and Claude Code's own row are recorded as diagnosis | `handoff-delay`: 1.5 s more before each handoff |
| `held-undecided-behind` | c-held-status-view, L0 to L4, L-reason, L-count | Claude Code frozen (SIGSTOP of its own pid) with its transcript unreadable: F undecided 30 s after its handoff; G and H show "Held: waiting behind an earlier message the session has not confirmed" within 30 s of their wait start; F shows the undecided input's held line in the waiting line's place; at F's 30 s bound G goes past F to the frozen Claude Code and waits for its own take (`awaiting_take`, which no count counts), H behind G, and until G's own bound the session line reads "2 messages held, starting with one the session has not confirmed", Dispatch's count of F and H; a reload keeps F's and H's held lines and G's waiting line alone; no Retry, no Delivered; after SIGCONT F, G, H are written once each, in order | `undecided-unreasoned`: the undecided input reported `behind_undecided`; `count-leaves-undecided`: the session count leaves out the undecided input |
| `unrecorded-refused` | c-unrecorded-refusals, the named test | the bridge restarted with the store down; a person's Send refused `frame_unrecorded` more than three times, held `record_unsaved` on its live row, never failed, no notice; once the store returns, written once | `relay-counts-unrecorded`: the relay counts those refusals |
| `unrecorded-stopped` | c-unrecorded-refusals, the named test | the same, with a turn of the daemon's running: Stop names the Send at once, Dispatch sets `withdrawn_at`, the row says Not run; the withdrawal is journaled once the store returns; the Send never runs, after the store returns or after a restart | `stop-skips-unrecorded`: the Stop withdraws no Send refused unrecorded |
| `gone-undecided` | c-not-lost-local, step (13) | Dispatch reads F's handoff record before the handoff; the whole session killed with F handed to a frozen Claude Code; past the gone horizon F reads the undecided line, never Not delivered, no Retry, also after a reload | `no-handoff-record`: the bridge asks for no handoff record |
| `gone-never-handed` | c-not-lost-local, step (13)'s G row | G queued behind a running turn and never handed over; the whole session killed; past the gone horizon G reads "Not delivered", not the undecided line | `handoff-before-queue`: the handoff record asked while G waits in the queue |
| `answer-idless` | c-recovery-answer-live, L1 | a transcript fixture with two consecutive id-less answers and an id-less recovery-record answer with a Legion display identity, past the first page; a live Send's answer; each once, in order, one identity across a reload, the Legion one labelled Legion's, none a native `message.id`, Dispatch's history read giving their texts | `idless-rejected`: an answer without `message.id` omitted |
| `stop-writable` | c-output-durability, Stop | F handed over and queued in Claude Code behind an 8 s Stop hook, the journal writable: the Stop's records are durable before its cancel and interrupt, which go out within 1 s of the press; Dispatch answers `stopped` within 4 s naming F, and F's row says Not run; Claude Code's turn ends within 2 s of the press, as the bridge's `stopped` answer line or its turns watch shows; the view shows "The turn stopped."; F never runs; the next message works in the same session | `stop-interrupt-before-records`: the cancel and the interrupt go out before the records are durable |
| `stop-stall` | c-output-durability, Stop's stall variant | the same with the store blocked at the press: the cancel and the interrupt go out 1 s after the press with the records pending, Dispatch answers `stopped` within 4 s and names F only where its withdrawal is durable; a turns watch report counts only before the store returns, since until then the bridge's loop does not act on Claude Code's held lines | `stop-no-press-bound`: the Stop waits for its records with no bound |
| `stop-rewrite` | c-output-durability, Stop's rewrite variant | as `stop-stall`, with a rewrite of the journal in progress at the press in place of the blocked store: the seam bridge starts it as the row holds the rewrite seam, and the row presses only once that rewrite's sync is held | `stop-no-press-bound`; `rewrite-not-started`: the seam bridge starts no rewrite as the row holds the seam |
| `stop-bound-durable` | c-legacy-stop-withdrawal, Bound-durable-view on S6's set-up (the gate) | Claude Code frozen, with its transcript unreadable, before F's handoff, so F has no state; G and H wait behind F in the bridge's queue, neither handed over nor saved; the Stop gets no result by its 4 s bound: the bridge answers `not_taken` naming nothing, Dispatch answers that it could not stop, and the view never shows "The turn stopped."; its give-back line reads 0 lines and 1 intents, its intent for F durable before its press and the released record of F's attempt durable in the journal's file and the store's row; G and H are held back, with no handover and no withdrawal in the journal; no card of F, G or H reads withdrawn; the whole session killed once the released record is durable, then F, G and H each run once, in order, and no card reads withdrawn; again with the session killed before the Stop's bound, once its records are durable: the restart withdraws F for good, F's card shows `Failed: Claude Code did not run this message: the Legion bridge withdrew it (…). Send it again to run it.` once and never Delivered, F never runs, and G and H each run once, in order | `stop-targets-nothing`: the Stop records no intent for a person's Send; `not-taken-withdraws-queue`: a Stop that did not take withdraws the Sends it held back; `not-taken-plugin-withdraws`: the plugin withdraws the Sends it holds when the Stop is answered `not_taken`; `released-ignored-at-restart`: the restart keeps an intent its released record dropped; `restart-drops-stop-intent`: the restart reads no Stop's intent |
| `stop-bound-durable-intent` | c-legacy-stop-withdrawal, Bound-durable-view's intent path | as `stop-bound-durable`, on `stop-writable`'s set-up: G queued in Claude Code behind the 8 s Stop hook and H behind G in the bridge's queue, Claude Code frozen at the press; G stands in F's place and H in G's and H's | the five controls of `stop-bound-durable` |

`stop-bound-durable` is the gate of Bound-durable-view.
On 2.1.310 and 2.1.311 its Stop's only object is F, through its intent and its cancel: a frame a frozen Claude Code leaves undecided goes past at its 30 s bound, so no line is saved behind it, and G and H stay plain queued lines.
A Stop that takes out lines saved behind an undecided input and gives them back, across a kill and a crash, is proven by the bridge's unit rows in `packages/daemon/internal/claudebridge`, whose Claude Code reports no lifecycle state: `TestAStopWhileAFrameWithNoStateIsUndecidedGivesBackTheSendSavedBehindIt`, `TestABoundDurableStopGivesBackEveryKindOfLineInItsQueue`, `TestALineOfASendAStopHoldsWaitsForTheStopsOutcome`, `TestARewriteDuringAStopsWaitKeepsTheSendItGivesBack` and `TestARestartAfterACrashDuringAStopsWaitConfirmsItsWithdrawals`.
The row's run record names them: its `row-elsewhere` line in `proof.jsonl` and `savedLineRows` in its facts.

A control is a patch under [`claude-served-rows/controls/`](../claude-served-rows/controls/) that `--control <name>` applies to the checkout before the builds and reverts at the end; the run then runs only the rows it controls, and must fail each on the assertion the table names.

## In a build Job

```sh
legion-remote-test.sh --ref <commit> --namespace builds-linux --browser --cpus 4 --mem 8Gi --deadline 5400 \
  --artifacts /work/sr-out --sh 'bash scripts/e2e/claude-served-rows.sh --out /work/sr-out'
```

The builds take about seven minutes; the busiest minute of a Send-to-handoff run on both pins used 4.9 cores and its memory peaked at 2.5 GiB of the gVisor sandbox.

## Evidence

`--out` holds `report.md` and `report.json`, each row's verdict on each pin with the assertion a failed row failed and the values it was judged on; `proof.jsonl`, the run's record; `provider.jsonl`, every model request and when its answer went out; `store.jsonl`, each change of the store proxy; `stack.json` and `launch-builder.json`; `logs/`; and `rows/<row>-<pin>/`, with `facts.json`, the screenshots, each bridge's stderr and frames, each launch's record, and per session its journal (file and store row), transcript and plugin data.

Exit status: 0 every selected row passed; 1 a row or a step failed (`FAIL <step>: …`); 2 refused.
