# held-in-flight-limit.sh

- `held-in-flight-limit.sh`

  a person's Send behind a session's full in-flight limit of agent frames that the bridge holds because its journal cannot be opened, on a real Claude Code tmux pane under the real `legion start` daemon:
  Dispatch's live view says within 30 s that earlier messages are held, says it again after a reload, and clears once storage returns and the frames are handed over;
  the Send arrives once and after every frame;
  and the session consumer's MaxAckPending, read back from JetStream at start and after each listener and plugin restart, is the listener's own.
  Manual, never CI: it builds the whole stack, fetches Claude Code and drives Chromium, so it runs in a build Job.

```sh
HELD_LIMIT_PIN=2.1.311 HELD_LIMIT_PLUGIN=current \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/held-in-flight-limit.sh     # → "held in-flight limit: PASS, plugin …", exit 0
HELD_LIMIT_PIN=2.1.310 HELD_LIMIT_PLUGIN=release HELD_LIMIT_RELEASE_TGZ=<sjawhar-claude-envoy-10.0.6.tgz> \
  HELD_LIMIT_TMUX_SRC=<tmux sources> LEGION_TEST_PG_DSN=… bash scripts/e2e/held-in-flight-limit.sh
```

## What it asserts

`held-in-flight-limit.ts read` judges eight assertions from the evidence and writes each with the values it was judged on to `report.md` and `report.json`.
The expected text is the live view's session line for the reason shown (`sessionHeldLine` in `packages/dispatch/web/src/features/agent-view/AgentConversationPage.tsx`), with N the bridge's count: for `record_unsaved`, "N messages held: the session's record cannot be saved" ("1 message held: …" for one).
The bridge's count is the session's `held_count` and `held_reason` that Dispatch stores from the bridge's report, which the live view's helper reads from Dispatch's agent list every second, at once after each change of the line, and just before and after reading the line at each screenshot, and logs as each changes, with every read logged beside it with the time it started.
The page reads that list on its own poll, every 15 s, and again as soon as Dispatch stores a count (`session_held.updated`), so a line read at a moment is held to the records Dispatch held in the 20 s before it; a line the page changed to may also show the count of the read the helper makes at once after the change, the first read that started at or after the change and within 10 ms of it, and a screenshot's line is held to the reads made just before and after it read the line.
A count only a later read found is never admitted for a line the page changed to, so a page that draws a count before Dispatch stores it fails wherever the read made at the change does not find that count; no log can show whether Dispatch stored a count between the page's drawing and that read, since the helper reads the line about every 200 ms.
The frames in flight (`num_ack_pending`) are recorded and are not N: frames still in the plugin or the listener are not held by the bridge.

| assertion | judged on |
| :--- | :--- |
| the session's held line with the bridge's count at its first sight, within 30 s of the wait start | the wait starts when Dispatch stores the Send; the live view logs the text of `data-testid="session-held"` each time it changes; the line in force at the wait start, or else the first that shows after it, shows within 30 s (0 s where it already showed) and is the expected text of a positive count and reason the bridge reported; every text logged in those 30 s is recorded |
| the session's held line with the bridge's count after a reload | the first line the reloaded page shows, within 30 s, is the same |
| the session's held line with the bridge's count after the bridge restart, before storage returns | the line the page shows at the `before-restore` screenshot is the same; the new bridge reports its count once for each frame it takes back, many times between two reads of the helper, so that screenshot waits until the count has not changed for 3 s and then up to 30 s for the line to show it (`held-in-flight-limit.ts settled`) |
| the Send's card shows no Retry and no Delivered while held | at the `held`, `reloaded` and `before-restore` screenshots, the page shows the Send's row (`AgentThread.tsx`'s user row: `agent-message-user`, `agent-message-other` or `agent-send-held`, holding the Send's token), with no control in it named Retry and no "Delivered" in its text; the row's text, its `agent-delivery-notice` lines and its controls are recorded at each |
| the line clears within 30 s once storage returns | the page shows no line within 30 s of the journal file's restore, and the line does not show again; every line and every count the bridge reported after the restore are recorded |
| the Send arrives once, as the person's own turn, after the frames | one transcript user row (or `queued_command` attachment) holds the Send's token, and its text is the person's own turn, not a card (a card's text opens with the line `envoy:`), one model request carries it in its newest user text, no request's context holds it twice, every frame reached the transcript, and the Send's row and first request come after every frame's |
| the consumer setting read back | each reading at `start`, `after-listener-restart`, `after-plugin-restart` (or `after-plugin-kill`) and `after-bridge-restart` has the session consumer's `max_ack_pending` equal to the listener's own, `bus.SessionConsumerMaxAckPending` as `packages/envoy/internal/bus/session_consumers.go` declares it |
| the frames outstanding and the Send waiting | when the Send is published, the consumer's `num_ack_pending` is the frame count, that many frames are delivered above its ack floor, and the Send's message waits after its delivered sequence |

The Send's row at the `cleared` screenshot (`not-cleared` where the line did not clear) is recorded as `cardAfterClear`, and not judged.
So is the drain: how many frames reached the transcript in each minute after the restore, the time of the last one and of the Send.

## The rig

Everything is built from the checkout: `legion`, the Envoy listener, Dispatch with its web app (`bun run build:web`), natsd, fixturebuckets and dev-oidc-issuer, and claude-envoy with `packages/claude-envoy/scripts/build.ts --out`.
`HELD_LIMIT_PLUGIN=release` takes claude-envoy 10.0.6 from `HELD_LIMIT_RELEASE_TGZ` in its place, held to the published asset's sha256, and refuses a release whose `legion.daemonApiVersion` is not the contract `scripts/daemon-contract.sh` prints for the checkout.
10.0.6 is the newest claude-envoy release with no `take_receipts` mark that this head's daemon accepts.

Claude Code is the native `@anthropic-ai/claude-code-linux-x64` build of `HELD_LIMIT_PIN` from the npm registry, held to the registry's integrity and to the binary's sha256.
Every pane calls a Messages stand-in of the helper's own (`provider`) as its `ANTHROPIC_BASE_URL`, which answers each request at once and logs its newest user text and the run's tokens in it.

The daemon runs `legion start` under `runtime: tmux` with `worker_backends: {implementer: claude}`.
The root architect is [`lib/pane-stub.py`](./lib/pane-stub.md#libpane-stubpy); the implementer is real Claude Code under `legion worker-shim` and `legion claude-bridge`.
The pane reaches Dispatch through `DISPATCH_URL` and `DISPATCH_TOKEN_FILE` given as `provider_keys`, so the bridge posts the session's held count to Dispatch.
A `dispatch_url` in `legion.yaml` would open the daemon's workflow, which logs in as GitHub Apps.

There is one plain Envoy listener, on a port a keeper holds ([`lib/held-port.py`](./lib/held-port.md#libheld-portpy)), so the listener restarts on the same port.
Dispatch serves its web app and trusts `X-Dispatch-User` (`DISPATCH_IDENTITY=header:X-Dispatch-User`), which Chromium sends on every request.
Chromium is Playwright's own, from `PLAYWRIGHT_BROWSERS_PATH`, unless `HELD_LIMIT_CHROMIUM` names another.

A `/proc` monitor (`monitor`) records each process of the pane: the bridge, Claude Code with its sha256, and the plugin with the manifest of the directory it runs from.
`tmux pipe-pane` and `capture-pane` keep each generation's screen, where the bridge logs.

## The steps

1. An anchor: a person's Send through Dispatch, answered.

2. The session's journal file, `<CLAUDE_CONFIG_DIR>/legion-bridge/<session>.jsonl`, is made unreadable (mode 000), and the pane's Claude Code is killed.
   The daemon resumes the claim on the same session, and the new bridge cannot open its journal, so it hands Claude Code nothing the journal does not record.
   A read-only directory would not do: the journal's open sets its directory to 0700 before it reads the file (`OpenJournal`, `packages/daemon/internal/claudebridge/journal.go`).

3. `start`: the session consumer read back.

4. `HELD_LIMIT_FRAMES` agent frames, by default the listener's own window, each a `POST /v1/messages/send` through the listener with a token of its own, eight at a time.
   The run waits until the consumer holds them unacknowledged.

5. A person's Send through Dispatch, behind them; the consumer read back, and every message above its ack floor listed.

6. The live view's session line, a screenshot, a reload, the line again and a screenshot.
   Each screenshot also writes the page's text beside it and logs the session line and the Send's row as they are then.

7. The listener stopped and started on its port, then the consumer read back.

8. The pane's plugin killed; where Claude Code starts it again, the consumer is read back once it registers.

9. The pane's Claude Code killed again, so the daemon resumes the claim on a bridge whose journal still cannot open; the consumer read back.
   Once the bridge's count has not changed for 3 s and the line shows it, or 30 s after that, the line again and a screenshot.

10. The journal file given its mode back; the line read until it clears, and a screenshot.

11. The Send waited for until the stand-in answered it and no model request came for 30 s; the consumer read back.

A wait after step 4 that runs out is a finding the report judges, not the end of the run: the run goes on to the report.
The two waits after the restore, for the clear and for the Send, share one bound, `HELD_LIMIT_DRAIN_SECONDS` from the restore; each also ends after 300 s with no model request, and the log says which of the three ended it.
Each change of the session line and of the bridge's count goes to the log as a `live` line as well as to `browser/live.jsonl`.

## Inputs

| input | default | meaning |
| :--- | :--- | :--- |
| `HELD_LIMIT_PIN` | required | Claude Code `2.1.310` or `2.1.311` |
| `HELD_LIMIT_PLUGIN` | required | `current`, claude-envoy built from the checkout, or `release`, claude-envoy 10.0.6 |
| `HELD_LIMIT_RELEASE_TGZ` | required for `release` | the published `sjawhar-claude-envoy-10.0.6.tgz` |
| `HELD_LIMIT_FRAMES` | the listener's own window | how many frames to send; a smaller count leaves room in the window, so the Send does not wait |
| `HELD_LIMIT_DRAIN_SECONDS` | 600 + 8 per frame | the bound of the waits after the restore; a pane took about 5 s to take each frame |
| `HELD_LIMIT_EVIDENCE` | a fresh directory under `TMPDIR` | where the evidence is kept |
| `HELD_LIMIT_TMUX_SRC` | unset | tmux sources for `lib/build-tmux.sh`, read only where no tmux is on `PATH` |
| `HELD_LIMIT_CHROMIUM` | Playwright's own | a Chromium to launch |
| `LEGION_TEST_PG_DSN` | required | a loopback PostgreSQL with pgvector, where the run creates and drops a database for Dispatch and one for the daemon |

## In a build Job

A Legion pod runs none of it.
`--browser` gives the Job the browser image, which has Chromium, PostgreSQL, `jq`, `python3` and a C toolchain but no tmux, so the tmux sources go in as a staged input:

```sh
legion-remote-test.sh --ref <commit> --namespace builds-linux --browser --cpus 4 --mem 8Gi --deadline 11400 \
  --input tmuxsrc.tgz=<object>#<generation>@<sha256> --input release.tgz=<object>#<generation>@<sha256> \
  --artifacts /work/held-limit --out <log> \
  --sh 'HELD_LIMIT_PIN=2.1.311 HELD_LIMIT_PLUGIN=release HELD_LIMIT_RELEASE_TGZ="$RT_INPUTS/release.tgz" HELD_LIMIT_TMUX_SRC="$RT_INPUTS/tmuxsrc.tgz" HELD_LIMIT_EVIDENCE=/work/held-limit/evidence bash scripts/e2e/held-in-flight-limit.sh'
```

The drain after the restore hands every frame to Claude Code, one turn each, at about 5 s a frame, so the drain of the full window takes about 85 minutes.
The default bound for 1024 frames is 8792 s; the builds and the steps before the restore take about 20 minutes, so `--deadline 11400` leaves the report and the store of the artifacts inside it.

## Evidence

`HELD_LIMIT_EVIDENCE` holds `report.md` and `report.json`; `run.json` (the head, the pin, the plugin's manifest, Claude Code's version and sha256, the listener's window and the frame count); `marks.jsonl`, the time of each step; `consumer.jsonl`, each reading of the session's consumers by its label; `outstanding.jsonl`, the messages above the ack floor when the Send was published; `frames.jsonl` and `sends/`; `provider.jsonl`; `processes.jsonl`; `claim-*.json`, the claim at each generation; `transcript.jsonl`; `dispatch-thread.json`; `bridge-journal/` and `plugin-data/`; `pane-*.log` and `pane-*-history.txt`; `browser/live.jsonl`, every change of the session line and, at each screenshot, the line and the Send's row; the screenshots `browser/held.png`, `browser/reloaded.png`, `browser/before-restore.png` and `browser/cleared.png`, each with the page's text beside it as `browser/<name>.txt`; and `logs/`.

Exit status: 0 when every assertion passes, 1 when one fails or a step before the frames fails (`FAIL <step>: …`).
