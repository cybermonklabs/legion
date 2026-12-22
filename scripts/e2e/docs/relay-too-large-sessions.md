# relay-too-large-sessions.sh

Runs the live check for messages too large to relay against the real sessions it starts, captures every external output that check reads, and checks the check's reader against committed captures of those outputs.
By default it starts and judges an Oh My Pi session, a Claude Code session and a Codex session; `--sessions` names another set.
It has three modes:

- The live proof (the default) runs the stack, sends the check's steps 1 to 3, reads step 4, and has [`lib/relay-too-large-parser.ts`](../lib/relay-too-large-parser.ts) judge the run.
  Exit 0 means the judge found every pass criterion met for every requested session.

- `--capture-fixtures <dir>` runs the same stack and steps with a fixed, predetermined batch of probes, keeps every raw answer, and judges nothing.
  Exit 0 means the capture finished, not that the feature passed.

- `--check-fixtures <dir>` runs the parser's fixture check over committed captures and starts nothing.

The live proof and the capture are manual only, never CI: they need a model provider and a loopback Postgres with pgvector.
The fixture check needs only `bun`.

```bash
# The live proof at this checkout, with all three sessions (its directory: --evidence, or a new
# mktemp -d under $TMPDIR):
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  SESSION_DELIVERY_CODEX_BASE_URL='http://<model-gateway-host>:<port>/v1' \
  SESSION_DELIVERY_CODEX_MODEL='<model the gateway lists>' \
  bash scripts/e2e/relay-too-large-sessions.sh --evidence "$EVIDENCE/relay-proof/head"

# The negative control (listener and plugins built from a recorded full commit SHA), which
# must fail:
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  SESSION_DELIVERY_CODEX_BASE_URL='http://<model-gateway-host>:<port>/v1' \
  SESSION_DELIVERY_CODEX_MODEL='<model the gateway lists>' \
  bash scripts/e2e/relay-too-large-sessions.sh \
    --build-from <40-char-sha> \
    --evidence "$EVIDENCE/relay-proof/baseline"

# A deployed Oh My Pi and Claude Code client build (this checkout's listener with plugins from a
# recorded full commit SHA):
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  bash scripts/e2e/relay-too-large-sessions.sh \
    --sessions pi,cc \
    --plugins-from <40-char-sha> \
    --evidence "$EVIDENCE/relay-proof/plugins-<short-sha>"

# A deployed codex-envoy release's build, judged on its Codex session alone:
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  SESSION_DELIVERY_CODEX_BASE_URL='http://<model-gateway-host>:<port>/v1' \
  SESSION_DELIVERY_CODEX_MODEL='<model the gateway lists>' \
  bash scripts/e2e/relay-too-large-sessions.sh \
    --sessions codex \
    --plugins-from <40-char-sha> \
    --evidence "$EVIDENCE/relay-proof/codex-<short-sha>"

# The capture of every output shape, at this checkout and at the baseline:
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  SESSION_DELIVERY_CODEX_BASE_URL='http://<model-gateway-host>:<port>/v1' \
  SESSION_DELIVERY_CODEX_MODEL='<model the gateway lists>' \
  bash scripts/e2e/relay-too-large-sessions.sh --capture-fixtures "$EVIDENCE/relay-fixtures/head"

LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  SESSION_DELIVERY_CODEX_BASE_URL='http://<model-gateway-host>:<port>/v1' \
  SESSION_DELIVERY_CODEX_MODEL='<model the gateway lists>' \
  bash scripts/e2e/relay-too-large-sessions.sh \
    --build-from <40-char-sha> \
    --capture-fixtures "$EVIDENCE/relay-fixtures/baseline"

# The fixture check, which needs no stack, Postgres or model key:
bash scripts/e2e/relay-too-large-sessions.sh --check-fixtures scripts/e2e/testdata/relay-too-large
```

## The sessions a run requests

`--sessions <list>` names the sessions the run starts and judges: `pi` (Oh My Pi), `cc` (Claude Code) and `codex` (the Codex CLI), each at most once, separated by commas.
The default is `pi,cc,codex`.
The driver refuses (exit 2), before it reads any other input or builds anything, an empty list, a name it does not know, a list that is not names separated by single commas, and a name given twice; `--check-fixtures` takes no `--sessions`, since it starts no session.
It reads the list with the harness's own parse, [`lib/select-sessions.sh`](lib/select-sessions.md#libselect-sessionssh), so it refuses what the harness would.
It takes the sessions in the order the harness starts them, `pi`, then `cc`, then `codex`, whatever order the list gives, and hands the harness that list as its own `--sessions`.
`manifest.json` records them under `sessions.requested`, beside the option as given (`sessions.given`, `null` for the default).
That record is the run's independent record of its participants: the judge holds each requested session to every criterion and no other session.
A requested session whose banner lines, manifest record or outputs are missing fails the run, and nothing a run lacks removes a session from judgment.
A run of `codex` alone, as a Job for a codex-envoy release's build runs, is judged on its Codex session alone.

A run that requests `codex` needs `SESSION_DELIVERY_CODEX_BASE_URL` and `SESSION_DELIVERY_CODEX_MODEL`, and the driver refuses it (exit 2) without them.
The harness reads both from the driver's environment, which it inherits, together with the key `SESSION_DELIVERY_MODEL_KEY_FILE` names.
`manifest.json` records the base URL and the model as their values under `inputs_env`, and never the key.
A run that requests neither `pi` nor `cc` needs no `ANTHROPIC_BASE_URL`, and records none.

## How it runs

The live proof and the capture launch [`envoy-session-delivery.sh`](envoy-session-delivery.md) with `--serve --sessions <list>`, `SESSION_DELIVERY_EVIDENCE_DIR=<dir>/stack` and `ENVOY_CONSUMER_NAMES=fixed`, forwarding `--build-from` or `--plugins-from` when given.
They do not source or replace the harness.
Both `--build-from` and `--plugins-from` require full 40-character commit SHAs present in the local checkout, and the checkout must have no modifications to tracked files so `HEAD` matches the manifest.
Each run needs a new or empty directory: the capture's `<dir>`, or the live proof's `--evidence <dir>`.
A symlink to a directory counts as that directory, so a symlink to a non-empty one is refused too.
A live proof given no `--evidence` makes its own with `mktemp -d "${TMPDIR:-/tmp}/relay-too-large-sessions.XXXXXX"`.

Before starting the stack, the driver installs `natscli` (`github.com/nats-io/natscli/nats@v0.5.2`) into `<dir>/bin/nats` and builds `scripts/e2e/lib/relay-capture-sizes.go` via `go build -overlay` inside `packages/envoy`.
The sizing helper calls the checkout's own `bus.Stream`, `contracts.LegacyAgentSubject`, `bus.SessionConsumerName`, `bus.RelayFrameHeaderBytes`, and `contracts.AgentSendEnvelope` without writing files into the checkout or duplicating listener builders in shell.

Once the harness prints its serving line, the driver discovers everything from three sources and checks each one independently before injecting anything:

- The `--serve` banner in `serve.stdout` supplies each requested session's ID and transcript path, `CLAUDE_CONFIG_DIR` where `cc` runs, `CODEX_HOME` where `codex` runs, the Dispatch URL, the evidence directory, and the harness PID.
  The banner must hold each requested session's own line once, the directory line right after it where the session has one, and its transcript line right after those, one transcript line for each requested session, and no line of a session the run did not request.
  The PID is the one its `stop it with` line names, which every run prints; where `cc` runs, its `restart Claude Code` line must name the same PID, and where it does not, the banner must hold no such line.
  The driver cross-checks the session IDs against `GET /v1/sessions` (requiring `delivery == "consumer"`), the Dispatch URL against `keep-dispatch.port` and `GET /healthz`, the evidence path against `<dir>/stack`, and the PID against the launched process.
  It holds each transcript to the file the harness keeps it in: Oh My Pi's a regular file under `<dir>/stack/sessions/pi/sessions`, Claude Code's the one file `<CLAUDE_CONFIG_DIR>/projects/*/<session>.jsonl`, and Codex's rollout a regular file under `<CODEX_HOME>/sessions` whose name holds the session ID.
  `CLAUDE_CONFIG_DIR` must be `<dir>/stack/sessions/cc/config`, and `CODEX_HOME` `<dir>/stack/sessions/codex/codex-home`.

- The consumed port files `stack/ports/keep-listener-shared.port` and `stack/ports/keep-dispatch.port` are awaited with `read_port_file` from [`lib/port-file.sh`](lib/port-file.md), copied raw into `discovery/ports/`, and validated as one decimal port in `1..65535` on one newline-ended line.
  Each port is checked against `/proc/net/tcp` and socket holders via `listening_holders` from [`lib/rig.sh`](lib/rig.md), requiring the `held-port.py keep` producer whose `--port-file` names that exact file, and against the service's `/healthz` endpoint.

- `stack/logs/natsd.log` is copied to `discovery/natsd.log`, and its client and monitor `HOST:PORT` addresses are read with `report_address` from [`lib/rig.sh`](lib/rig.md).
  Both addresses must use loopback IPv4 hosts (`127.x.y.z`) with decimal octets in `0..255` and ports in `1..65535`.
  The driver checks each exact address in `/proc/net/tcp` with `listening_holders PORT [HOST]` from [`lib/rig.sh`](lib/rig.md), passing the logged host instead of the default `127.0.0.1`.
  Both sockets must be held by the single `natsd` process launched with `-p -1 -m -1 -js -store_dir <dir>/stack/nats-store`.
  Its `/healthz` must report `ok`, and its `/varz` must confirm `max_payload` equals `1048576` and `port` equals the client port.

For each requested session (`pi`, then `cc`, then `codex`), the driver writes every input file and its manifest record before sending:

1. Read `nats consumer info ENVOY_NOTIFICATIONS s-<session> --json` while the stack runs, then publish one valid `source: "agent"` envelope of exactly `M - 100` (`1048476`) bytes onto `notifications.agent.<session>` with `nats pub --jetstream --force-stdin -H Nats-Msg-Id:<event-id>`, retaining stdout and stderr.
   Cross-read the stored message with `nats stream get --last-for --json` and verify byte-for-byte data equality and the `Nats-Msg-Id` header.

2. Send a known short later message via `POST /v1/messages/send` to listener `shared`, keeping raw headers, body, status, and curl stderr, and cross-read the stored copy.
   Wait up to `RELAY_CAPTURE_SETTLE_S` for each session consumer's `ack_floor.stream_seq` to reach the later message with zero pending and zero unacknowledged messages, hold `RELAY_CAPTURE_HOLD_S`, and snapshot `listener-shared.log`, each requested session's transcript, and each consumer (`after-later`).

3. Send one multi-line calibration message per session (`<first-line>\n` plus 512 ASCII letters) through `POST /v1/messages/send`, read its stored copy back from the stream, and compute exact `overhead` and `stored_header_bytes` alongside the builder reading from `relay-capture-sizes`.
   From those dimensions alone, size each probe: an envelope of `M + 1` bytes, then 20 bytes shorter each, its expected sizes recorded in `manifest.json` before it is sent.
   The capture lays down its whole batch before sending any of it, down to the first envelope whose `data_bytes + stored_header_bytes <= M` (the relay-band probe, confirmed past the head's `relay_room`), sends every probe in the batch, and keeps every raw answer regardless of status.
   The live proof lays each probe down just before sending it, and stops at the first answer that is not `413` or at the first `413` whose body names a relay frame (`which reaches a session in a relay frame of`), sending no shorter text after either.
   A live ladder that reaches the head's `relay_room` with neither stops there, and its judge fails it.
   Both record `k` (`planned_band_probes` and `admitted_band_probes`) from the laid-down probes and curl's `%{http_code}` rather than from log parsing.
   Read the last stored sequence per subject, wait for consumers to settle, and snapshot `listener-shared.log`, each transcript, each consumer, and `/v1/sessions` (`after-probes`).

4. Stop the harness with `SIGTERM` and wait for it to finish its own teardown and drop its database.
   The driver never sends `SIGKILL` to the harness.

The capture then ends.
The live proof runs `bun scripts/e2e/lib/relay-too-large-parser.ts --judge <dir>`, which writes `<dir>/verdict.json` (`{pass, failures, summary}`), keeps that verdict in `manifest.json` under `verdict`, and exits with the judge's status.

## The judge

The judge reads only the run's directory, and only formats the committed fixtures hold.
Its participants are the sessions `sessions.requested` names: it fails a run whose manifest names none, names a session it does not know or names one twice, records `clients.<label>` of a session it did not request, or lacks the record of one it did.
It takes the independent values from the run's `manifest.json` (the requested sessions and their records, the inputs, the stream's read-back copies, the sockets' holders, the harness's command and PID) and holds every requested session to every pass criterion of the check:

- Discovery agrees: the banner names exactly the requested sessions, each with the session ID, transcript path and directory (`CLAUDE_CONFIG_DIR`, `CODEX_HOME`) the run recorded, and the evidence directory and PID; both port files, the Dispatch URL, natsd's logged ports, `/v1/sessions` (a row with `delivery` `consumer` for each requested session), `/varz` (`max_payload` of `1048576`) and the three `/healthz` bodies.

- natscli acknowledged each injection in `ENVOY_NOTIFICATIONS` at the sequence the stream holds it at, and the later send was answered `200` for the session with the message the stream holds.

- Each consumer's ack floor was short of the injection before it, passed the injection's sequence after the later message, and passed the later message's sequence after the probes.

- Each transcript holds exactly one notice whose summary is the one the relay writes, `a message too large to deliver: <event ID> on <topic>, 1048476 bytes`, with the injected event ID and its topic, before exactly one later message, the calibration once after them, and no record of a probe.
  A record that names a longer event ID, topic or size in that summary is no notice of the injection.
  Only conversation records count: Oh My Pi's `envoy-message` cards and user messages, Claude Code's non-meta user messages and queued prompts, and the Codex records below.

- Listener `shared`'s log holds exactly one notice WARN line (`session relay sent a notice in place of a message too large to relay; the session's answer to the notice settles the message`) for each requested session, naming its session ID, stream sequence, event ID and topic, after the later message and after the probes, and no `session relay acknowledged a message too large to relay; the session does not receive it` line.

- Step 3 starts at a `413` naming no relay frame (the message's physical size with its headers), shortens by 20 bytes per probe, and ends at a `413` naming the relay frame (`a message of N bytes, which reaches a session in a relay frame of F bytes with the relay's headers, against the server's max payload of 1048576 bytes`), with the sizes its inputs give and no answer that is not `413`.
  A run against main stops at its first `200`, which the judge names.

### The Codex rollout

A Codex session's transcript is its rollout, `<CODEX_HOME>/sessions/<yyyy>/<mm>/<dd>/rollout-<time>-<session ID>.jsonl`.
Its first record must be its `session_meta`, whose `payload.id` is the session's ID; a rollout of another session is refused.
The Codex plugin puts an Envoy message into the conversation by one of two routes (`packages/claude-envoy/src/codex/codex-delivery.ts`), and the reader counts the one canonical record of each:

- `queue`: while the session is idle, `codex queue` starts a turn of the message, which Codex records as an `event_msg` whose `payload.type` is `item_completed` with a `UserMessage` item that has an ID, the record `codex-transcript.ts` reads as a user turn.
  It is counted once per item ID, however often its record recurs.

- `hook`: while a turn runs, the plugin's `PostToolUse` hook hands the waiting messages to the model at its next tool call as additional context, which Codex records as a `response_item` message with role `developer` and content kind `hooks.additional_context`.
  It is counted only where its text opens with the plugin's inbox header, `Messages delivered to this session while it worked (Envoy, through the Envoy plugin):` (`inboxContext` in `packages/claude-envoy/src/codex/codex-inbox.ts`).

No other record counts: not the `response_item` copy with role `user` that Codex writes beside a queued turn for the model, not an assistant's `AgentMessage` or `response_item`, and not the harness's first prompt, `Reply with the one word: ready.`, which matches no target.
One hook record can carry several messages, so in a rollout the reader counts each occurrence of a target in each counted record, at a place: the record's line, then the character offset of the match in the record's text.
"Once" counts those occurrences across both kinds of record, so a message that reaches the session by both routes counts twice and fails, and "before" and "after" compare places, so a notice and the later message quoted in one hook record pass in the order the record quotes them.
The judge's `verdict.json` names, for the Codex session, the route of each occurrence of the notice, the later message and the calibration, under `summary.sessions.codex.routes` (`notice`, `later` and `calibration`, each a list of `{line, offset, route}`), and the reading itself under `summary.sessions.codex.transcript.places`.
An Oh My Pi or Claude Code record is one message, so its reading lists each record once and its verdict holds no routes.

## The fixture check

`--check-fixtures <dir>` runs `bun scripts/e2e/lib/relay-too-large-parser.ts --check-fixtures <dir>` and exits with its status.
The committed fixtures live in `scripts/e2e/testdata/relay-too-large/`.
Most are excerpts of one head capture and one `--build-from` baseline capture of an Oh My Pi and a Claude Code session, each a whole raw file or whole lines of one, byte for byte.
The Codex fixtures are composed, not captured, since no capture of a run with a Codex session is committed yet: their records take the shapes of the Codex 0.171.0 rollouts in `packages/claude-envoy/tests/fixtures/codex/`, their banners the lines `envoy-session-delivery.sh` prints, and `manifest.json` says so for each.
Their [`manifest.json`](../testdata/relay-too-large/manifest.json) names each fixture's source file and the capture commands (`--serve` launch, `held-port.py` keepers, `natsd` launch), with Job names left as `job/<capture-job>`, and holds an expected value for each one.
Those values come from the captures' inputs and independent reads, or from what a composed fixture was composed to hold, never from the parser.
`sides.codex` holds the composed Codex session's facts for the head and the baseline, and the run's own record behind each composed banner: the sessions it requested and each one's ID, transcript and directory.

The check fails unless:

- every fixture the table below lists is present, with its source and its expected value in `manifest.json`;

- every head fixture reads exactly as `manifest.json` expects and passes every criterion of the judge, both Codex head rollouts included, and each composed banner names exactly the sessions its record requested;

- every baseline fixture reads exactly as `manifest.json` expects, the judge's criteria reject the baseline for main's reasons (no notice in any transcript, main's silent-acknowledgement WARN line once per session after step 1 and `1 + k` times after the probes, and a `200` for the band probe), and its discovery agrees;

- each mutation of the fixtures fails the check with its own diagnostic.
  A mutation that changes or names a PID, a port or a session ID reads that value from the fixtures' own `manifest.json` rather than pinning the captured one.

The mutations cover a missing fixture, source or expected value; a missing, duplicated or misordered notice or later-message record; a probe's text in a transcript; malformed `413` and later-send answers and wrong probe sizes; a consumer floor that did not advance; a missing, duplicated or wrong-session WARN line; a wrong publish stream or sequence; a later send answered other than `200`; missing, duplicated, empty or misordered banner fields; missing, non-numeric and out-of-range port files; a natsd log with no client or monitor port; and discovered IDs, paths and ports that disagree with the independent record.
For Codex they also cover a notice whose `UserMessage` is gone though its `user` copy is kept, an `AgentMessage` or assistant echo in its place, a notice delivered twice, the later message by both routes, a hook record without the inbox header or of another content kind, a probe's text in a queued turn, the rollout of another session or with no `session_meta` first, the later message before the notice across records and inside one hook record, and a notice in main's rollout.
For the selection they cover a Codex session line twice, a `CODEX_HOME` line missing or before its session line, a transcript line away from its session's lines, a transcript line too many, a requested session the banner does not name, a session it names that the run did not request, a restart line or `CLAUDE_CONFIG_DIR` line in a banner with no Claude Code session, a restart line that names another PID than the `stop it with` line, a `stop it with` line that names no PID, and an independent record that names a session twice, names an unknown one, or holds a field of a session it does not request.
Both entry points use `discoveryFailures` and `healthzFailures` from [`lib/relay-too-large-files.ts`](../lib/relay-too-large-files.ts).
Each supplies its file names and independent expected values.
The fixture mutations therefore exercise the live judge's discovery and health rules.
The baseline fixture check uses `discoveryFailures` with no `/varz` file and runs no health check.
The committed baseline fixtures hold no `/varz` or `/healthz` body.
[`lib/relay-too-large-parser.test.ts`](../lib/relay-too-large-parser.test.ts) runs the check, each reader, each mutation and the judge, a Codex-only run directory among them.

| Fixture | Source in its capture | Read as |
| :--- | :--- | :--- |
| `consumer-before.json`, `consumer-after.json` | head `pi/consumer-before.json`, `pi/consumer-after-later.json` | `nats consumer info --json` |
| `physical-413.*`, `relay-413.*` | head `pi/probe-00.*`, `pi/probe-08.*` | curl `-D` headers and JSON body |
| `pi-notice.jsonl`, `claude-notice.jsonl` | head transcript snapshots after the probes | Oh My Pi and Claude Code transcripts |
| `pi-baseline.jsonl`, `claude-baseline.jsonl` | baseline transcript snapshots after the probes | Oh My Pi and Claude Code transcripts |
| `codex-notice.jsonl` | composed: the notice by the `queue` route, then the later message by the `hook` route, in a record of its own | Codex rollout |
| `codex-notice-hook.jsonl` | composed: the notice and the later message together in one `hook` record | Codex rollout |
| `codex-baseline.jsonl` | composed: main's rollout, with no notice | Codex rollout |
| `baseline-admitted.*`, `baseline-physical-413.*` | baseline `pi/probe-08.*`, `pi/probe-00.*` | curl `-D` headers and JSON body |
| `shared-head.log`, `shared-baseline.log` | listener `shared` log snapshots after the probes | listener JSON log lines |
| `stored-publish.stdout`, `stored-publish.stderr` | head `pi/stored-publish.*` | `nats pub --jetstream` output |
| `later-send.*`, `later-stored.json` | head `pi/later-send.*`, `pi/later-stored.json` | curl answer, `nats stream get --json` |
| `serve-banner-head.txt`, `serve-banner-baseline.txt` | each `serve.stdout`, `== serve` to the serving line | `--serve` banner |
| `serve-banner-all.txt`, `serve-banner-codex.txt` | composed: the head's banner for `--sessions pi,cc,codex` and for `--sessions codex` | `--serve` banner |
| `ports/keep-*-{head,baseline}.port` | each `discovery/ports/*.port` | `held-port.py` port file |
| `natsd-ports-{head,baseline}.log` | each `discovery/natsd.log` | natsd log |
| `sessions-{head,baseline}.body` | each `discovery/sessions.body` | `GET /v1/sessions` |
| `natsd-varz.body`, `*-healthz.body` | head `discovery/*` | natsd `/varz`, the three `/healthz` |

Raw HTTP bodies keep a `.body` name so the tree's formatter leaves their bytes as captured.

## Inputs

| Variable | Default | Meaning |
| :--- | :--- | :--- |
| `LEGION_TEST_PG_DSN` | required | Loopback Postgres with pgvector for `envoy-session-delivery.sh` |
| `SESSION_DELIVERY_MODEL_KEY_FILE` | required | Readable, non-empty file holding the sessions' model key; never read or printed by this driver |
| `ANTHROPIC_BASE_URL` | required with `pi` or `cc` | Model gateway URL for the Oh My Pi and Claude Code sessions |
| `SESSION_DELIVERY_CODEX_BASE_URL` | required with `codex` | OpenAI Responses-compatible base URL, its `/v1` included, the Codex session's provider calls; recorded in `manifest.json` |
| `SESSION_DELIVERY_CODEX_MODEL` | required with `codex` | Model the Codex session runs, which the endpoint must list for the key; recorded in `manifest.json` |
| `RELAY_CAPTURE_SERVE_S` | `3600` | Seconds to wait for the harness serving line |
| `RELAY_CAPTURE_SETTLE_S` | `300` | Seconds per session to wait for consumer settlement in each phase |
| `RELAY_CAPTURE_HOLD_S` | `30` | Seconds to hold after consumer settlement before taking snapshots |

The live proof and the capture need these; `--check-fixtures` reads none of them.
The driver gives `envoy-session-delivery.sh` its own `SESSION_DELIVERY_EVIDENCE_DIR`, `<dir>/stack`, whatever the caller set.
It gives it `ENVOY_CONSUMER_NAMES=fixed` the same way, and `manifest.json` records that value under `command.harness.env` and `inputs_env`.
The harness hands that naming mode to both listeners, and the sizes helper names each session's consumer `s-<session>` (`bus.SessionConsumerName`), the name the fixed mode gives it, which step 1 and every settle wait read.
In the fresh mode the listeners would name that consumer `session~<random>`, and no consumer `s-<session>` would exist.
The driver refuses the harness's prebuilt parts (`SESSION_DELIVERY_NATSD_BIN`, `SESSION_DELIVERY_DISPATCH_BIN`, `SESSION_DELIVERY_OIDC_ISSUER_BIN`, `SESSION_DELIVERY_LISTENER_BIN`, `SESSION_DELIVERY_LEGION_BIN` and `SESSION_DELIVERY_WEB_DIST`) with exit `2`: the harness then builds every part from the commits the manifest names, since the driver cannot tell which commit built a part its caller hands it.
Every other `SESSION_DELIVERY_*` variable (such as the model, the Claude Code version or the Codex endpoint) passes through unchanged.
The driver unsets any caller `NATS_*` variables before invoking `natscli`.

## Evidence layout

The live proof and the capture write the same layout, with one directory and one set of snapshots for each requested session:

- `manifest.json` (`schema: "relay-too-large-capture/1"`, `mode: "live"` or `"capture-fixtures"`, `complete: true|false`, and `verdict`, which stays `null` for a capture and holds the judge's verdict for a live proof): run metadata, the requested sessions (`sessions`), exact commands, full source SHAs, tool hashes, the inputs the run took (`inputs_env`, with the Codex endpoint and model where `codex` runs), discovery records and cross-checks, predetermined expected values (with the records each transcript's reading counts, `expected.transcript_records`), per-session inputs (`clients.<label>`), stored cross-reads, consumer reads, probe dimensions and answers, `k` provenance, snapshots, and the `formats` inventory of every external format read or retained.

- `verdict.json` (live proof only): the judge's `{pass, failures, summary}`, its summary naming the requested sessions (`requested`) and, for each, its reading, ack floors and probes, and for Codex the route of each delivery (`routes`).

- `serve.stdout`: complete stdout and stderr of `envoy-session-delivery.sh --serve`, including the startup banner.

- `discovery/`: raw `ports/keep-listener-shared.port` and `ports/keep-dispatch.port`, `natsd.log`, `proc-net-tcp.txt`, `sockets/*.err`, `/healthz` and `/varz` raw HTTP exchanges, `sessions.*`, and `sizes-<label>.json` for each requested session.

- `inputs/`: injection envelopes, later-send requests, calibration texts and requests, and probe texts and requests, each named by its session's label.

- `pi/`, `cc/` and `codex/`, one for each requested session: `consumer-before.*`, `consumer-after-later.*`, `consumer-after-probes.*`, `stored-publish.{stdout,stderr}`, `inject-stored.*`, `later-send.*`, `later-stored.*`, `calibration-send.*`, `calibration-stored.*`, `calibration-sizes.*`, `probe-sizes.*`, `probe-NN.{headers,body,status,curl.err}`, and `last-stored-after-probes.*`.

- `snapshots/`: `listener-shared.{after-later,after-probes}.log`, `<label>.{after-later,after-probes}.jsonl` for each requested session (for `codex`, copies of its rollout), and `sessions-after-probes.*`.

- `stack/`: the raw `envoy-session-delivery.sh --serve` evidence directory.
  With `codex`, it also holds the harness's Codex evidence: `codex/` (npm's install), `codex-preflight/`, `logs/codex-*`, and `sessions/codex/`, whose `codex-home/sessions/` holds the rollout the banner names.
  Keep `stack/` as private durable Job evidence only: its session configuration files under `stack/sessions/` hold ephemeral run tokens and must never be copied into public repository fixtures.

## Exit status

- `--check-fixtures`: `0` when the fixtures pass, `1` when any of them, its expected value or a mutation fails (each `FAIL` line names it).

- `--capture-fixtures`: `0` when the capture completed and `manifest.json` has `complete: true` (no feature verdict).

- The live proof: `0` only when the judge passed every requested session; `1` when it did not (each `FAIL` line, and `verdict.json`, names a criterion), as for a `--build-from` baseline.

- `1`: a step of the capture or the live proof failed (`FAIL <step>: ...`, also recorded in `manifest.json` under `failure`).

- `2`: a refusal the driver makes itself before it starts the stack: invalid arguments (an option given an empty value, and a `--sessions` list the grammar above refuses, among them), a missing prerequisite environment input or tool, a prebuilt part, a dirty checkout, or a non-empty run directory.
  A prerequisite only `envoy-session-delivery.sh` checks is not one of these: a harness that exits before its serving line fails the `serve` step with `1`, whatever its own status, and `serve.stdout` holds its reason.

- `130` / `143`: interrupted by `SIGINT` / `SIGTERM` (the exit trap still sends `SIGTERM` to the harness and waits for teardown).
