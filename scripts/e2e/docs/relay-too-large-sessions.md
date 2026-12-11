# relay-too-large-sessions.sh

Runs the live check for messages too large to relay against a real Oh My Pi session and a real Claude Code session, captures every external output that check reads, and checks the check's reader against committed captures of those outputs.
It has three modes:

- The live proof (the default) runs the stack, sends the check's steps 1 to 3, reads step 4, and has [`lib/relay-too-large-parser.ts`](../lib/relay-too-large-parser.ts) judge the run.
  Exit 0 means the judge found every pass criterion met for both sessions.

- `--capture-fixtures <dir>` runs the same stack and steps with a fixed, predetermined batch of probes, keeps every raw answer, and judges nothing.
  Exit 0 means the capture finished, not that the feature passed.

- `--check-fixtures <dir>` runs the parser's fixture check over committed captures and starts nothing.

The live proof and the capture are manual only, never CI: they need a model provider and a loopback Postgres with pgvector.
The fixture check needs only `bun`.

```bash
# The live proof at this checkout (its directory: --evidence, or a new mktemp -d under $TMPDIR):
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  bash scripts/e2e/relay-too-large-sessions.sh --evidence "$EVIDENCE/relay-proof/head"

# The negative control (listener and both plugins built from a recorded full commit SHA), which
# must fail:
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  bash scripts/e2e/relay-too-large-sessions.sh \
    --build-from <40-char-sha> \
    --evidence "$EVIDENCE/relay-proof/baseline"

# A deployed client build (this checkout's listener with plugins from a recorded full commit SHA):
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  bash scripts/e2e/relay-too-large-sessions.sh \
    --plugins-from <40-char-sha> \
    --evidence "$EVIDENCE/relay-proof/plugins-<short-sha>"

# The capture of every output shape, at this checkout and at the baseline:
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  bash scripts/e2e/relay-too-large-sessions.sh --capture-fixtures "$EVIDENCE/relay-fixtures/head"

LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  bash scripts/e2e/relay-too-large-sessions.sh \
    --build-from <40-char-sha> \
    --capture-fixtures "$EVIDENCE/relay-fixtures/baseline"

# The fixture check, which needs no stack, Postgres or model key:
bash scripts/e2e/relay-too-large-sessions.sh --check-fixtures scripts/e2e/testdata/relay-too-large
```

## How it runs

The live proof and the capture launch [`envoy-session-delivery.sh`](envoy-session-delivery.md) with `--serve`, `SESSION_DELIVERY_EVIDENCE_DIR=<dir>/stack` and `ENVOY_CONSUMER_NAMES=fixed`, forwarding `--build-from` or `--plugins-from` when given.
They do not source or replace the harness.
Both `--build-from` and `--plugins-from` require full 40-character commit SHAs present in the local checkout, and the checkout must have no modifications to tracked files so `HEAD` matches the manifest.
Each run needs a new or empty directory: the capture's `<dir>`, or the live proof's `--evidence <dir>`.
A symlink to a directory counts as that directory, so a symlink to a non-empty one is refused too.
A live proof given no `--evidence` makes its own with `mktemp -d "${TMPDIR:-/tmp}/relay-too-large-sessions.XXXXXX"`.

Before starting the stack, the driver installs `natscli` (`github.com/nats-io/natscli/nats@v0.5.2`) into `<dir>/bin/nats` and builds `scripts/e2e/lib/relay-capture-sizes.go` via `go build -overlay` inside `packages/envoy`.
The sizing helper calls the checkout's own `bus.Stream`, `contracts.LegacyAgentSubject`, `bus.SessionConsumerName`, `bus.RelayFrameHeaderBytes`, and `contracts.AgentSendEnvelope` without writing files into the checkout or duplicating listener builders in shell.

Once the harness prints its serving line, the driver discovers everything from three sources and checks each one independently before injecting anything:

- The `--serve` banner in `serve.stdout` supplies the Oh My Pi and Claude Code session IDs, both transcript paths, `CLAUDE_CONFIG_DIR`, the Dispatch URL, the evidence directory, and the harness PID.
  The driver cross-checks the session IDs against `GET /v1/sessions` (requiring `delivery == "consumer"`), the transcript paths against the real files under `stack/`, the Dispatch URL against `keep-dispatch.port` and `GET /healthz`, the evidence path against `<dir>/stack`, and the PID against the launched process.

- The consumed port files `stack/ports/keep-listener-shared.port` and `stack/ports/keep-dispatch.port` are awaited with `read_port_file` from [`lib/port-file.sh`](lib/port-file.md), copied raw into `discovery/ports/`, and validated as one decimal port in `1..65535` on one newline-ended line.
  Each port is checked against `/proc/net/tcp` and socket holders via `listening_holders` from [`lib/rig.sh`](lib/rig.md), requiring the `held-port.py keep` producer whose `--port-file` names that exact file, and against the service's `/healthz` endpoint.

- `stack/logs/natsd.log` is copied to `discovery/natsd.log`, and its client and monitor `HOST:PORT` addresses are read with `report_address` from [`lib/rig.sh`](lib/rig.md).
  Both addresses must use loopback IPv4 hosts (`127.x.y.z`) with decimal octets in `0..255` and ports in `1..65535`.
  The driver checks each exact address in `/proc/net/tcp` with `listening_holders PORT [HOST]` from [`lib/rig.sh`](lib/rig.md), passing the logged host instead of the default `127.0.0.1`.
  Both sockets must be held by the single `natsd` process launched with `-p -1 -m -1 -js -store_dir <dir>/stack/nats-store`.
  Its `/healthz` must report `ok`, and its `/varz` must confirm `max_payload` equals `1048576` and `port` equals the client port.

For both clients (`pi`, then `cc`), the driver writes every input file and its manifest record before sending:

1. Read `nats consumer info ENVOY_NOTIFICATIONS s-<session> --json` while the stack runs, then publish one valid `source: "agent"` envelope of exactly `M - 100` (`1048476`) bytes onto `notifications.agent.<session>` with `nats pub --jetstream --force-stdin -H Nats-Msg-Id:<event-id>`, retaining stdout and stderr.
   Cross-read the stored message with `nats stream get --last-for --json` and verify byte-for-byte data equality and the `Nats-Msg-Id` header.

2. Send a known short later message via `POST /v1/messages/send` to listener `shared`, keeping raw headers, body, status, and curl stderr, and cross-read the stored copy.
   Wait up to `RELAY_CAPTURE_SETTLE_S` for each session consumer's `ack_floor.stream_seq` to reach the later message with zero pending and zero unacknowledged messages, hold `RELAY_CAPTURE_HOLD_S`, and snapshot `listener-shared.log`, both transcripts, and both consumers (`after-later`).

3. Send one multi-line calibration message per client (`<first-line>\n` plus 512 ASCII letters) through `POST /v1/messages/send`, read its stored copy back from the stream, and compute exact `overhead` and `stored_header_bytes` alongside the builder reading from `relay-capture-sizes`.
   From those dimensions alone, size each probe: an envelope of `M + 1` bytes, then 20 bytes shorter each, its expected sizes recorded in `manifest.json` before it is sent.
   The capture lays down its whole batch before sending any of it, down to the first envelope whose `data_bytes + stored_header_bytes <= M` (the relay-band probe, confirmed past the head's `relay_room`), sends every probe in the batch, and keeps every raw answer regardless of status.
   The live proof lays each probe down just before sending it, and stops at the first answer that is not `413` or at the first `413` whose body names a relay frame (`which reaches a session in a relay frame of`), sending no shorter text after either.
   A live ladder that reaches the head's `relay_room` with neither stops there, and its judge fails it.
   Both record `k` (`planned_band_probes` and `admitted_band_probes`) from the laid-down probes and curl's `%{http_code}` rather than from log parsing.
   Read the last stored sequence per subject, wait for consumers to settle, and snapshot `listener-shared.log`, both transcripts, both consumers, and `/v1/sessions` (`after-probes`).

4. Stop the harness with `SIGTERM` and wait for it to finish its own teardown and drop its database.
   The driver never sends `SIGKILL` to the harness.

The capture then ends.
The live proof runs `bun scripts/e2e/lib/relay-too-large-parser.ts --judge <dir>`, which writes `<dir>/verdict.json` (`{pass, failures, summary}`), keeps that verdict in `manifest.json` under `verdict`, and exits with the judge's status.

## The judge

The judge reads only the run's directory, and only formats the committed fixtures hold.
It takes the independent values from the run's `manifest.json` (the inputs, the stream's read-back copies, the sockets' holders, the harness's command and PID) and holds both sessions to every pass criterion of the check:

- Discovery agrees: the banner's session IDs, transcript paths, `CLAUDE_CONFIG_DIR`, evidence directory and PID, both port files, the Dispatch URL, natsd's logged ports, `/v1/sessions`, `/varz` (`max_payload` of `1048576`) and the three `/healthz` bodies.

- natscli acknowledged each injection in `ENVOY_NOTIFICATIONS` at the sequence the stream holds it at, and the later send was answered `200` for the session with the message the stream holds.

- Each consumer's ack floor was short of the injection before it, passed the injection's sequence after the later message, and passed the later message's sequence after the probes.

- Each transcript holds exactly one notice whose summary is the one the relay writes, `a message too large to deliver: <event ID> on <topic>, 1048476 bytes`, with the injected event ID and its topic, before exactly one later message, the calibration once after them, and no record of a probe.
  A record that names a longer event ID, topic or size in that summary is no notice of the injection.
  Only conversation records count: Oh My Pi's `envoy-message` cards and user messages, and Claude Code's non-meta user messages and queued prompts.

- Listener `shared`'s log holds exactly one notice WARN line (`session relay sent a notice in place of a message too large to relay; the session's answer to the notice settles the message`) for each session, naming its session ID, stream sequence, event ID and topic, after the later message and after the probes, and no `session relay acknowledged a message too large to relay; the session does not receive it` line.

- Step 3 starts at a `413` naming no relay frame (the message's physical size with its headers), shortens by 20 bytes per probe, and ends at a `413` naming the relay frame (`a message of N bytes, which reaches a session in a relay frame of F bytes with the relay's headers, against the server's max payload of 1048576 bytes`), with the sizes its inputs give and no answer that is not `413`.
  A run against main stops at its first `200`, which the judge names.

## The fixture check

`--check-fixtures <dir>` runs `bun scripts/e2e/lib/relay-too-large-parser.ts --check-fixtures <dir>` and exits with its status.
The committed fixtures live in `scripts/e2e/testdata/relay-too-large/`, excerpts of one head capture and one `--build-from` baseline capture, each a whole raw file or whole lines of one, byte for byte.
Their [`manifest.json`](../testdata/relay-too-large/manifest.json) names each fixture's source file and the capture commands (`--serve` launch, `held-port.py` keepers, `natsd` launch), with Job names left as `job/<capture-job>`, and holds an expected value for each one.
Those values come from the captures' inputs and independent reads, never from the parser.

The check fails unless:

- every fixture the table below lists is present, with its source and its expected value in `manifest.json`;

- every head fixture reads exactly as `manifest.json` expects and passes every criterion of the judge;

- every baseline fixture reads exactly as `manifest.json` expects, the judge's criteria reject the baseline for main's reasons (no notice in either transcript, main's silent-acknowledgement WARN line once per session after step 1 and `1 + k` times after the probes, and a `200` for the band probe), and its discovery agrees;

- each mutation of the fixtures fails the check with its own diagnostic.
  A mutation that changes or names a PID, a port or a session ID reads that value from the fixtures' own `manifest.json` rather than pinning the captured one.

The mutations cover a missing fixture, source or expected value; a missing, duplicated or misordered notice or later-message record; a probe's text in a transcript; malformed `413` and later-send answers and wrong probe sizes; a consumer floor that did not advance; a missing, duplicated or wrong-session WARN line; a wrong publish stream or sequence; a later send answered other than `200`; missing, duplicated, empty or misordered banner fields; missing, non-numeric and out-of-range port files; a natsd log with no client or monitor port; and discovered IDs, paths and ports that disagree with the independent record.
Both entry points use `discoveryFailures` and `healthzFailures` from [`lib/relay-too-large-files.ts`](../lib/relay-too-large-files.ts).
Each supplies its file names and independent expected values.
The fixture mutations therefore exercise the live judge's discovery and health rules.
The baseline fixture check uses `discoveryFailures` with no `/varz` file and runs no health check.
The committed baseline fixtures hold no `/varz` or `/healthz` body.
[`lib/relay-too-large-parser.test.ts`](../lib/relay-too-large-parser.test.ts) runs the check, each reader, each mutation and the judge.

| Fixture | Source in its capture | Read as |
| :--- | :--- | :--- |
| `consumer-before.json`, `consumer-after.json` | head `pi/consumer-before.json`, `pi/consumer-after-later.json` | `nats consumer info --json` |
| `physical-413.*`, `relay-413.*` | head `pi/probe-00.*`, `pi/probe-08.*` | curl `-D` headers and JSON body |
| `pi-notice.jsonl`, `claude-notice.jsonl` | head transcript snapshots after the probes | Oh My Pi and Claude Code transcripts |
| `pi-baseline.jsonl`, `claude-baseline.jsonl` | baseline transcript snapshots after the probes | Oh My Pi and Claude Code transcripts |
| `baseline-admitted.*`, `baseline-physical-413.*` | baseline `pi/probe-08.*`, `pi/probe-00.*` | curl `-D` headers and JSON body |
| `shared-head.log`, `shared-baseline.log` | listener `shared` log snapshots after the probes | listener JSON log lines |
| `stored-publish.stdout`, `stored-publish.stderr` | head `pi/stored-publish.*` | `nats pub --jetstream` output |
| `later-send.*`, `later-stored.json` | head `pi/later-send.*`, `pi/later-stored.json` | curl answer, `nats stream get --json` |
| `serve-banner-head.txt`, `serve-banner-baseline.txt` | each `serve.stdout`, `== serve` to the serving line | `--serve` banner |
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
| `ANTHROPIC_BASE_URL` | required | Model gateway URL for the sessions |
| `RELAY_CAPTURE_SERVE_S` | `3600` | Seconds to wait for the harness serving line |
| `RELAY_CAPTURE_SETTLE_S` | `300` | Seconds per session to wait for consumer settlement in each phase |
| `RELAY_CAPTURE_HOLD_S` | `30` | Seconds to hold after consumer settlement before taking snapshots |

The live proof and the capture need these; `--check-fixtures` reads none of them.
The driver gives `envoy-session-delivery.sh` its own `SESSION_DELIVERY_EVIDENCE_DIR`, `<dir>/stack`, whatever the caller set.
It gives it `ENVOY_CONSUMER_NAMES=fixed` the same way, and `manifest.json` records that value under `command.harness.env` and `inputs_env`.
The harness hands that naming mode to both listeners, and the sizes helper names each session's consumer `s-<session>` (`bus.SessionConsumerName`), the name the fixed mode gives it, which step 1 and every settle wait read.
In the fresh mode the listeners would name that consumer `session~<random>`, and no consumer `s-<session>` would exist.
The driver refuses the harness's prebuilt parts (`SESSION_DELIVERY_NATSD_BIN`, `SESSION_DELIVERY_DISPATCH_BIN`, `SESSION_DELIVERY_OIDC_ISSUER_BIN`, `SESSION_DELIVERY_LISTENER_BIN`, `SESSION_DELIVERY_LEGION_BIN` and `SESSION_DELIVERY_WEB_DIST`) with exit `2`: the harness then builds every part from the commits the manifest names, since the driver cannot tell which commit built a part its caller hands it.
Every other `SESSION_DELIVERY_*` variable (such as the model or the Claude Code version) passes through unchanged.
The driver unsets any caller `NATS_*` variables before invoking `natscli`.

## Evidence layout

The live proof and the capture write the same layout:

- `manifest.json` (`schema: "relay-too-large-capture/1"`, `mode: "live"` or `"capture-fixtures"`, `complete: true|false`, and `verdict`, which stays `null` for a capture and holds the judge's verdict for a live proof): run metadata, exact commands, full source SHAs, tool hashes, discovery records and cross-checks, predetermined expected values, per-client inputs, stored cross-reads, consumer reads, probe dimensions and answers, `k` provenance, snapshots, and the `formats` inventory of every external format read or retained.

- `verdict.json` (live proof only): the judge's `{pass, failures, summary}`.

- `serve.stdout`: complete stdout and stderr of `envoy-session-delivery.sh --serve`, including the startup banner.

- `discovery/`: raw `ports/keep-listener-shared.port` and `ports/keep-dispatch.port`, `natsd.log`, `proc-net-tcp.txt`, `sockets/*.err`, `/healthz` and `/varz` raw HTTP exchanges, `sessions.*`, and `sizes-{pi,cc}.json`.

- `inputs/`: injection envelopes, later-send requests, calibration texts and requests, and probe texts and requests.

- `pi/` and `cc/`: `consumer-before.*`, `consumer-after-later.*`, `consumer-after-probes.*`, `stored-publish.{stdout,stderr}`, `inject-stored.*`, `later-send.*`, `later-stored.*`, `calibration-send.*`, `calibration-stored.*`, `calibration-sizes.*`, `probe-sizes.*`, `probe-NN.{headers,body,status,curl.err}`, and `last-stored-after-probes.*`.

- `snapshots/`: `listener-shared.{after-later,after-probes}.log`, `{pi,cc}.{after-later,after-probes}.jsonl`, and `sessions-after-probes.*`.

- `stack/`: the raw `envoy-session-delivery.sh --serve` evidence directory.
  Keep `stack/` as private durable Job evidence only: its session configuration files under `stack/sessions/` hold ephemeral run tokens and must never be copied into public repository fixtures.

## Exit status

- `--check-fixtures`: `0` when the fixtures pass, `1` when any of them, its expected value or a mutation fails (each `FAIL` line names it).

- `--capture-fixtures`: `0` when the capture completed and `manifest.json` has `complete: true` (no feature verdict).

- The live proof: `0` only when the judge passed both sessions; `1` when it did not (each `FAIL` line, and `verdict.json`, names a criterion), as for a `--build-from` baseline.

- `1`: a step of the capture or the live proof failed (`FAIL <step>: ...`, also recorded in `manifest.json` under `failure`).

- `2`: a refusal the driver makes itself before it starts the stack: invalid arguments (an option given an empty value among them), a missing prerequisite environment input or tool, a prebuilt part, a dirty checkout, or a non-empty run directory.
  A prerequisite only `envoy-session-delivery.sh` checks is not one of these: a harness that exits before its serving line fails the `serve` step with `1`, whatever its own status, and `serve.stdout` holds its reason.

- `130` / `143`: interrupted by `SIGINT` / `SIGTERM` (the exit trap still sends `SIGTERM` to the harness and waits for teardown).
