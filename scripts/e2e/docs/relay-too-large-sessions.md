# relay-too-large-sessions.sh

Captures every external output shape consumed by the real-session check for messages too large to relay, against a real Oh My Pi session and a real Claude Code session.
This stage is capture-only.
It runs no proof verdict parser, selects no answer by response parsing, and keeps every raw answer from a fixed, predetermined batch.
Exit 0 means the capture finished, not that the feature passed.
Manual only, never CI: it needs a model provider and a loopback Postgres with pgvector.

```bash
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  bash scripts/e2e/relay-too-large-sessions.sh --capture-fixtures "$EVIDENCE/relay-fixtures/head"

# Negative-control baseline (listener and both plugins built from a recorded full commit SHA):
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  bash scripts/e2e/relay-too-large-sessions.sh \
    --build-from <40-char-sha> \
    --capture-fixtures "$EVIDENCE/relay-fixtures/baseline"

# Mixed rollout (this checkout's listener with plugins from a recorded full commit SHA):
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  SESSION_DELIVERY_MODEL_KEY_FILE=/path/to/model-key \
  ANTHROPIC_BASE_URL='http://<model-gateway-host>:<port>' \
  bash scripts/e2e/relay-too-large-sessions.sh \
    --plugins-from <40-char-sha> \
    --capture-fixtures "$EVIDENCE/relay-fixtures/plugins-<short-sha>"
```

## How it runs

The driver launches [`envoy-session-delivery.sh`](envoy-session-delivery.md) with `--serve` and `SESSION_DELIVERY_EVIDENCE_DIR=<capture-dir>/stack`, forwarding `--build-from` or `--plugins-from` when given.
It does not source or replace the harness.
Both `--build-from` and `--plugins-from` require full 40-character commit SHAs present in the local checkout, and the checkout must have no modifications to tracked files so `HEAD` matches the manifest.

Before starting the stack, the driver installs `natscli` (`github.com/nats-io/natscli/nats@v0.5.2`) into `<capture-dir>/bin/nats` and builds `scripts/e2e/lib/relay-capture-sizes.go` via `go build -overlay` inside `packages/envoy`.
The sizing helper calls the checkout's own `bus.Stream`, `contracts.LegacyAgentSubject`, `bus.SessionConsumerName`, `bus.RelayFrameHeaderBytes`, and `contracts.AgentSendEnvelope` without writing files into the checkout or duplicating listener builders in shell.

Once the harness prints its serving line, the driver discovers everything from three sources and checks each one independently before injecting anything:

- The `--serve` banner in `serve.stdout` supplies the Oh My Pi and Claude Code session IDs, both transcript paths, `CLAUDE_CONFIG_DIR`, the Dispatch URL, the evidence directory, and the harness PID.
  The driver cross-checks the session IDs against `GET /v1/sessions` (requiring `delivery == "consumer"`), the transcript paths against the real files under `stack/`, the Dispatch URL against `keep-dispatch.port` and `GET /healthz`, the evidence path against `<capture-dir>/stack`, and the PID against the launched process.

- The consumed port files `stack/ports/keep-listener-shared.port` and `stack/ports/keep-dispatch.port` are awaited with `read_port_file` from [`lib/port-file.sh`](lib/port-file.md), copied raw into `discovery/ports/`, and validated as one decimal port in `1..65535` on one newline-ended line.
  Each port is checked against `/proc/net/tcp` and socket holders via `listening_holders` from [`lib/rig.sh`](lib/rig.md), requiring the `held-port.py keep` producer whose `--port-file` names that exact file, and against the service's `/healthz` endpoint.

- `stack/logs/natsd.log` is copied to `discovery/natsd.log`, and its client and monitor ports are read with `report_port` from [`lib/rig.sh`](lib/rig.md).
  Both sockets must be held by the single `natsd` process launched with `-p -1 -m -1 -js -store_dir <capture-dir>/stack/nats-store`, its `/healthz` must report `ok`, and its `/varz` must confirm `max_payload` equals `1048576` and `port` equals the client port.

For both clients (`pi`, then `cc`), the driver writes every input file and its manifest record before sending:

1. Read `nats consumer info ENVOY_NOTIFICATIONS s-<session> --json` while the stack runs, then publish one valid `source: "agent"` envelope of exactly `M - 100` (`1048476`) bytes onto `notifications.agent.<session>` with `nats pub --jetstream --force-stdin -H Nats-Msg-Id:<event-id>`, retaining stdout and stderr.
   Cross-read the stored message with `nats stream get --last-for --json` and verify byte-for-byte data equality and the `Nats-Msg-Id` header.

2. Send a known short later message via `POST /v1/messages/send` to listener `shared`, keeping raw headers, body, status, and curl stderr, and cross-read the stored copy.
   Wait up to `RELAY_CAPTURE_SETTLE_S` for each session consumer's `ack_floor.stream_seq` to reach the later message with zero pending and zero unacknowledged messages, hold `RELAY_CAPTURE_HOLD_S`, and snapshot `listener-shared.log`, both transcripts, and both consumers (`after-later`).

3. Send one multi-line calibration message per client (`<first-line>\n` plus 512 ASCII letters) through `POST /v1/messages/send`, read its stored copy back from the stream, and compute exact `overhead` and `stored_header_bytes` alongside the builder reading from `relay-capture-sizes`.
   From those dimensions alone, lay down a fixed 20-byte-step probe ladder starting at `M + 1` bytes down to the first envelope whose `data_bytes + stored_header_bytes <= M` (the relay-band probe, confirmed past the head's `relay_room`), record all probe inputs and expected values in `manifest.json`, send every probe in the batch, and retain every raw answer regardless of status.
   Record `k` (`planned_band_probes` and `admitted_band_probes`) from the plan and curl's `%{http_code}` rather than from log parsing.
   Read the last stored sequence per subject, wait for consumers to settle, and snapshot `listener-shared.log`, both transcripts, both consumers, and `/v1/sessions` (`after-probes`).

4. Stop the harness with `SIGTERM` and wait for it to finish its own teardown and drop its database.
   The driver never sends `SIGKILL` to the harness.

## Inputs

| Variable | Default | Meaning |
| :--- | :--- | :--- |
| `LEGION_TEST_PG_DSN` | required | Loopback Postgres with pgvector for `envoy-session-delivery.sh` |
| `SESSION_DELIVERY_MODEL_KEY_FILE` | required | Readable, non-empty file holding the sessions' model key; never read or printed by this driver |
| `ANTHROPIC_BASE_URL` | required | Model gateway URL for the sessions |
| `RELAY_CAPTURE_SERVE_S` | `3600` | Seconds to wait for the harness serving line |
| `RELAY_CAPTURE_SETTLE_S` | `300` | Seconds per session to wait for consumer settlement in each phase |
| `RELAY_CAPTURE_HOLD_S` | `30` | Seconds to hold after consumer settlement before taking snapshots |

All other `SESSION_DELIVERY_*` variables (such as prebuilt binary inputs or model overrides) pass through unchanged to `envoy-session-delivery.sh`.
The driver unsets any caller `NATS_*` variables before invoking `natscli`.

## Evidence layout

Each capture requires a new or empty directory and writes:

- `manifest.json` (`schema: "relay-too-large-capture/1"`, `mode: "capture-fixtures"`, `verdict: null`, `complete: true|false`): run metadata, exact commands, full source SHAs, tool hashes, discovery records and cross-checks, predetermined expected values, per-client inputs, stored cross-reads, consumer reads, probe dimensions and answers, `k` provenance, snapshots, and the `formats` inventory of every external format read or retained.

- `serve.stdout`: complete stdout and stderr of `envoy-session-delivery.sh --serve`, including the startup banner.

- `discovery/`: raw `ports/keep-listener-shared.port` and `ports/keep-dispatch.port`, `natsd.log`, `proc-net-tcp.txt`, `sockets/*.err`, `/healthz` and `/varz` raw HTTP exchanges, `sessions.*`, and `sizes-{pi,cc}.json`.

- `inputs/`: predetermined injection envelopes, later-send requests, calibration texts and requests, and probe texts and requests.

- `pi/` and `cc/`: `consumer-before.*`, `consumer-after-later.*`, `consumer-after-probes.*`, `stored-publish.{stdout,stderr}`, `inject-stored.*`, `later-send.*`, `later-stored.*`, `calibration-send.*`, `calibration-stored.*`, `calibration-sizes.*`, `probe-sizes.*`, `probe-NN.{headers,body,status,curl.err}`, and `last-stored-after-probes.*`.

- `snapshots/`: `listener-shared.{after-later,after-probes}.log`, `{pi,cc}.{after-later,after-probes}.jsonl`, and `sessions-after-probes.*`.

- `stack/`: the raw `envoy-session-delivery.sh --serve` evidence directory.
  Keep `stack/` as private durable Job evidence only: its session configuration files under `stack/sessions/` hold ephemeral run tokens and must never be copied into public repository fixtures.

## Exit status

- `0`: capture completed and `manifest.json` has `complete: true` (no feature verdict).

- `1`: a capture step failed (`FAIL <step>: ...`, also recorded in `manifest.json` under `failure`).

- `2`: invalid arguments, missing prerequisite environment input or tool, dirty checkout, or non-empty capture directory.

- `130` / `143`: interrupted by `SIGINT` / `SIGTERM` (the exit trap still sends `SIGTERM` to the harness and waits for teardown).
