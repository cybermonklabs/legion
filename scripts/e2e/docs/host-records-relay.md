# host-records-relay

`host-records-relay.sh` drives packed Claude Code relay delivery against isolated PostgreSQL, NATS, a listener and scratch Dispatch. It runs the real pinned Claude Code 2.1.311 executable and production `legion claude-bridge`. The Messages backend is scripted. No transcript line stands in for a host operation.

## Run one schedule

Use a Linux runner with the checked-out frozen Bun workspace installed. Set `LEGION_TEST_PG_DSN` to an isolated loopback PostgreSQL server with pgvector. The driver creates separate Dispatch and session databases and deletes only those databases on exit. Never use `OMP_SESSION_SQL_DSN_FILE` as the test database.

```sh
bash scripts/e2e/host-records-relay.sh \
  --host claude --case handled --schedule effect-before-record \
  --evidence-dir /work/out/host-records-one
```

Required tools are Bun, Go, npm, psql, jq, curl, Python 3, socat, setsid, sha256sum, tar, Git and tmux. The driver builds the production plugin with `scripts/build.ts`, stages its workspace and packs it with its production `bun pm pack` hook. It installs Claude from the worker's committed npm lockfile and checks the executable's version. No model credential is needed.

`HOST_RECORDS_PREBUILT_DIR` can supply the six source-matched executables `natsd`, `fixturebuckets`, `envoy-listener`, `envoy-dispatch`, `dev-oidc-issuer` and `legion`. The driver records their hashes. The caller must retain the build source identity for supplied binaries.

## Selectors

Options are `--case`, `--schedule`, `--host`, `--base` and `--evidence-dir`. Cases are `conformance`, `handled`, `outage`, `upgrade`, `lost-record`, `follows`, `origin`, `stop`, `expiry`, `receipt-time`, `event-restore` and `all`. Unknown or inapplicable schedules return exit 2. Pi and Codex are not implemented and are refused. An omitted host is refused rather than reported as all-host acceptance.

The current checkpoint implements these Claude schedules:

- `conformance`: `store-unavailable`, `read-failure`, `effect-before-record`, `queue-operation-only`. The pod driver also has `replacement-fence`.
- `handled`: `effect-before-record`, `record-before-answer`, `after-answer`, `before-effect`, `burst-admission`, `source-collisions`, `terminal-retained-handle`, `bridge-repeat-echo`.
- `outage`: `before-admission`, `after-exposure`.
- `upgrade`: `keeper-blank-line`.
- `lost-record`: `record-deleted`, local `marked-card-fork`.
- `follows`: `restart-backlog`, `new-session`.
- `origin`: `session-dispatch-collision`.
- `receipt-time`: `requested-save-1x`, `requested-save-10x`. The pod driver also has `periodic-save-control`.

These are source implementations, not recorded passing proofs. `legacy-takeover`, `quoted-native-line`, `stop-not-known-retry`, `two-losses-quiet-control`, `database-restore` and pod `new-old-new` currently refuse before host startup. Therefore `--case all` cannot pass at this checkpoint. `--base` requires an exact 40-character commit for `upgrade` and `all`.

The terminal schedule uses tmux and the production retained session handle. Its sanitized before/after hook events must correlate the completed UUID, door and Dispatch message. The bridge-repeat schedule requires distinct N to complete before any further restart while a repeat-only echo remains unconfirmed. Those captures must be judged on the actual pinned process.

## Faults and evidence

Only `LEGION_HOST_RECORDS_PROOF_DIR` enables adapter controls. The driver writes `control.json` with `operation`, `action` and an optional `eventId`. Operations are `read`, `findRow`, `confirmRow`, `append`, `after-confirmRow` and `after-append`. Actions are `hold` and `unavailable`. The production seam writes sanitized `events.jsonl` and holds outside the mutation lock.

The crash schedules wait for the source boundary, inspect durable rows and records, kill actual run-bound executables, restart and replay at a new stream sequence. The queue-only negative control replaces the completed row with a queue-operation entry, preserves the SQL byte frontier and checks that only the later real delivery creates an eligible row.

Each schedule retains raw host output, transcript, records, source-bound hook events, NATS frames/replies, process termination evidence and a separate verdict. The root retains the invocation, source patch, source identity, package hash, binary hashes, model requests and `report.json`. Exit 0 means every selected schedule passed. Exit 1 means failure. Exit 2 means a refused prerequisite or schedule. Keep this evidence private.

## Receipt workload

Set `HOST_RECORDS_WORKLOAD_FILE` to JSON with `source.query`, `source.window`, `source.count` and `events[{offsetMs}]`. The source must describe the measured busiest retained minute or the merged workload profile. Do not include message contents or credentials.

Each schedule runs ten minutes, at 1x or 10x, with sixteen-message bursts every thirty seconds. It records storage, host arrival, durable completion and relay answer timestamps. It reports excluded busy samples and p99 against the original storage timestamp. `periodic-save-control` writes `keeper-control.json` containing `{"requestedSave":"periodic-only"}`. It requires the real keeper's sanitized opt-in event and requires the negative control to miss the two-second bound. A delayed driver is not this control.

## Runner placement

Use the subprocess-capable remote runner for relay work:

```sh
"$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox --omp \
  --artifacts /work/out/host-records \
  --script scripts/e2e/host-records-relay.sh \
  --host claude --case handled --schedule effect-before-record \
  --evidence-dir /work/out/host-records
```

The runner owns `--out`. The driver uses `--evidence-dir`. Pod proofs require the privileged Linux VM route described in [host-records-pod-kind](host-records-pod-kind.md).
