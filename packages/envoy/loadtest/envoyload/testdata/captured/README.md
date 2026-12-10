# Captured real-system fixtures (Side A)

These fixtures were captured by `loadtest/envoyload/spike.sh` in external Kubernetes Jobs on the build farm (`computeClass: build-nosandbox-c4d`, native Linux container runtime with cgroup v2) and scrubbed with `go run ./loadtest envoy-capture scrub` against a private rules file held outside the repository.
Private deployment names (bucket, cluster, node prefix, label domain, private registry host, issue key, and operator login) are replaced with numbered placeholders (`bucket-1`, `domain-1`, `host-1.example`, `identity-*`) recorded in `scrub-manifest.json`.
Wire captures (`*.wire`, `*.wire.gz`) and compressed profiles (`*.pb.gz`) are kept byte-exact (`audit/audit-advisories.wire.gz` is a lossless gzip of the 5,784,634-byte `audit-advisories.wire` capture, raw SHA-256 `1996ccf932877e8f7d2ab8091fc9ceea771965ac35521750dc0ea66092fd5315`, so every committed file stays under jj's 1 MiB snapshot limit).

## Capture runs

### Clean capture run (`mode: capture`)

- Job: `envoy-spike-spike-20261209-234456-fzbcm` (UID `e5bcbdae-5f9e-4332-b4b0-554013ab67b2`)
- Pod: `envoy-spike-spike-20261209-234456-fzbcm-zd5xm` (UID `3995220c-32c4-486a-8606-ecc900e95ee1`)
- Worker machine type (read from the node while the pod ran): `c4d-highmem-32`
- Admitted container image (H2 placement dry-run and execution): worker image digest `sha256:f72a03358a4e594c3f0a4f6d9c922d013087a9770ddb8a80532e4f6cbe89d348`
- Baseline Envoy image: `ghcr.io/cybermonklabs/legion/envoy@sha256:2430ff9ba93d623bf9cd22ff89f3fe580ab14451f297771187e7119816fcf60a` (commit `9c715778818bddbafebc9b15e6ab5b11b8e246d4`)
- Software versions observed in the pod: `nats-server: v2.15.3`, PostgreSQL `18.7` with `pgvector` `0.8.7`, Prometheus `v3.16.0` (archive SHA-256 `68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34`, verified before unpack), `natscli@v0.5.2`
- Timing (UTC): created `2026-12-09T23:45:11Z`, started `2026-12-09T23:45:15.115675976Z`, ended `2026-12-09T23:59:51.668126347Z`, manager Job condition `Complete=True` (`CompletionsReached`)
- `kubernetes.io/pod/latencies/pod_first_ready`: `1.510315` s (sampled `2026-12-09T23:45:53.690165Z`)
- Spike self-checks: `166/166` passed, `0` critical failures, `0` errors (`VERDICT complete critical_failures=0 errors=0`)
- Storage write and read-back: `capture.tgz` (`740,623` bytes, generation `1796860791211558`, SHA-256 `ab47ab0a55b65fe5133f312d5881862f5222cebbcabfa58130714f07ff2ced26`), `manifest.jsonl`, `checks.jsonl`, and `spike-complete.json` were written once via Cloud Storage JSON API with `ifGenerationMatch=0` and read back by pinned generation from the issue pod with matching SHA-256 digests.

### Failed-shape run (`mode: fail-shape`)

- Job: `envoy-spike-spike-fail-20261209-234456-wtlzb` (UID `6f3cfc46-b614-48de-ab51-e6aa69028d5c`)
- Worker machine type: `c4d-standard-4`
- Timing (UTC): created `2026-12-09T23:45:13Z`, failed `2026-12-09T23:45:46Z`, manager Job condition `Failed=True` (`BackoffLimitExceeded`, `failed: 2`)
- Purpose: captures the real manager failed-Job JSON (`manager/failed.json`) for `TestTheJudgeReadsEndedManagerJobRecords`.

## Capture manifest (Side A fixtures)

Each fixture below is listed in `scrub-manifest.json` with its exact scrubbed SHA-256 and byte count.

| Path | Capture command in `spike.sh` / submitter |
| --- | --- |
| `node/memory.current` | `cat /sys/fs/cgroup/memory.current` in container `nats-0` |
| `node/memory.stat` | `cat /sys/fs/cgroup/memory.stat` in container `nats-0` |
| `node/io.stat` | `cat /sys/fs/cgroup/io.stat` in container `nats-0` |
| `node/cgroup-fs-type.txt` | `stat -fc %T /sys/fs/cgroup` in container `nats-0` (`cgroup2fs`) |
| `node/proc-io` | `cat /proc/<pid>/io` of `nats-server` in container `nats-0` |
| `node/proc-status` | `cat /proc/<pid>/status` of `nats-server` in container `nats-0` |
| `node/proc-stat` | `cat /proc/<pid>/stat` of `nats-server` in container `nats-0` |
| `node/proc-net-tcp` | `cat /proc/net/tcp` in container `driver` during active NATS connections |
| `nats/varz.json` | `curl -sS http://127.0.0.1:8222/varz` |
| `nats/jsz-page-0.json` | `curl -sS "http://127.0.0.1:8222/jsz?accounts=true&streams=true&consumers=true&config=true&offset=0&limit=1"` |
| `nats/jsz-page-1.json` | `curl -sS "http://127.0.0.1:8222/jsz?accounts=true&streams=true&consumers=true&config=true&offset=1&limit=1"` |
| `nats/raftz.json` | `curl -sS http://127.0.0.1:8222/raftz` |
| `nats/heap.pb.gz` | `curl -sS http://127.0.0.1:6060/debug/pprof/heap` |
| `nats/heap-debug1.txt` | `curl -sS "http://127.0.0.1:6060/debug/pprof/heap?debug=1"` |
| `audit/audit-advisories.wire.gz` | `python3 spike/observe.py 4222 capture-audit '>' 240` (losslessly gzipped; captures `ENVOY`, `NOJS`, error, sourced-stream `JetStream`-kind no-client, and marker advisories) |
| `audit/subsz-{ENVOY,SYS,NOJS,AUDIT}-{before,after}.json` | `curl -sS "http://127.0.0.1:8222/subsz?subs=1&test=\$JS.EVENT.ADVISORY.API&acc=<account>"` before and after `capture-audit` subscribes |
| `audit/sys-varz.txt`, `audit/sys-varz.wire` | `nats --user capture-sys request '$SYS.REQ.SERVER.<id>.VARZ' ''` and raw wire request |
| `audit/quiet-varz.json` | `curl -sS http://127.0.0.1:8222/varz` before first JetStream request (`api.inflight` absent) |
| `audit/busy-varz.json` | `curl -sS http://127.0.0.1:8222/varz` during JetStream API burst (`api.inflight = 24`) |
| `audit/slow-consumer.jsonl` | `go run spike/slow.go` (`SetPendingLimits(1, -1)` recording `Dropped()` and `nats.ErrSlowConsumer`) |
| `audit/stream-add-sourced.txt` | `nats --user capture-accepted stream add CAPTURE_SOURCED --source ENVOY_NOTIFICATIONS` |
| `natscli/backup.txt`, `natscli/backup.txt.stderr` | `nats --user capture-accepted stream backup CAPTURE_BACKUP <dir>` |
| `natscli/restore.txt`, `natscli/restore.txt.stderr` | `nats --user capture-accepted stream restore CAPTURE_BACKUP <dir>` |
| `prometheus/alerts.json` | `curl -sS http://127.0.0.1:19090/api/v1/alerts` (active `pending` and `firing` alerts; `/api/v1/alerts` omits inactive rules) |
| `prometheus/targets.json` | `curl -sS http://127.0.0.1:19090/api/v1/targets` (active target `up` with live `lastScrape`) |
| `prometheus/rules.json` | `curl -sS http://127.0.0.1:19090/api/v1/rules` (`inactive`, `pending`, and `firing` rule states) |
| `prometheus/identity.json`, `prometheus/version.txt` | verified Prometheus `v3.16.0` archive metadata and `prometheus --version` |
| `9c715778/listener.prom` | `curl -sS http://127.0.0.1:<listener-metrics>/metrics` from baseline image `9c715778` |
| `9c715778/dispatch.prom` | `curl -sS http://127.0.0.1:<dispatch-metrics>/metrics` from baseline image `9c715778` |
| `9c715778/image-files.txt` | `crane export <baseline-image> - \| tar -tz` |
| `manager/active.json` | `kubectl -n builds get job/<clean-job> -o json` while `active: 1` |
| `manager/complete.json` | `kubectl -n builds get job/<clean-job> -o json` after `Complete=True` |
| `manager/failed.json` | `kubectl -n builds get job/<fail-job> -o json` after `Failed=True` (`BackoffLimitExceeded`) |
| `postgres.txt` | `initdb`, `pg_ctl start`, and `psql -c 'CREATE EXTENSION vector'` |
| `storage/insert.{json,status}` | Cloud Storage JSON API `POST /upload/storage/v1/b/<bucket>/o?uploadType=media&ifGenerationMatch=0` (HTTP 200) |
| `storage/get.{json,status}` | Cloud Storage JSON API `GET /storage/v1/b/<bucket>/o/<object>?generation=<gen>` (HTTP 200) |
| `storage/list.{json,status}` | Cloud Storage JSON API `GET /storage/v1/b/<bucket>/o?prefix=<prefix>&delimiter=/` (HTTP 200) |
| `storage/precondition-failed.{json,status}` | duplicate conditional `POST ...&ifGenerationMatch=0` (HTTP 412) |
| `storage/missing-generation.{json,status}` | `GET /storage/v1/b/<bucket>/o/<object>?generation=1` (HTTP 404) |

## Side B's raw captures (`taps/`)

Side B's taps read these raw captures of the same clean capture run, not copies of side A's fixtures.
They were scrubbed with the same command and rules; none of them held a private value.

| Path | Capture command in `spike.sh` |
| --- | --- |
| `taps/server-<n>/commands.sh`, `commands.trace`, `commands.stdout` | each server's raw socket script, its `set -x` trace with a UTC time on each command, and its output: every command below, as it ran |
| `taps/server-<n>/*.wire` | `spike/raw-request.py`, `spike/observe.py` and `spike/pull-ack.py` against server `<n>` as the users `capture-accepted`, `capture-denied` and `capture-observer`: the API success, JSON error, permission denial, direct get and consumer calls; the publish setup, purge, success, JSON error, denial and the two `HPUB`s with one `Nats-Msg-Id`; the accepted and denied NEXT; the inbox, API, ack, stream-subject and advisory copies; the pulls answered `+ACK`, `+TERM` and none past `max_deliver` |
| `taps/server-<n>/connz-all.json`, `connz-all-final.json`, `connz-subs.json`, `observer-readiness.json` | `curl -sS http://127.0.0.1:<monitor>/connz?...` during and after the commands, and the observers' readiness before the first command |
| `taps/logs/server-<n>.log` | `nats-server -c "$RUN/nats-<n>.conf" -l "$RUN/server-<n>.log"`: each server's own log, with the `Publish Violation` line of each denied publish and API request (nine over the three servers) |

## Side B's transport-error captures (`transport-errors/`)

Each file is one real request's returned error, captured in the package's test process against an in-process `nats-server` of the version `go.mod` pins (v2.15.1), each row on a server of its own.

| Path | Capture command |
| --- | --- |
| `transport-errors/timeout.json` | `cd packages/envoy && go test -count=1 -run '^TestCaptureTransportErrorObservations$' ./loadtest/envoyload/ -capture`: a subscriber takes the request and never answers, and the request returns `nats.ErrTimeout` at its deadline |
| `transport-errors/no_responders.json` | the same command: a request on a server with no JetStream and no responder, answered with the server's 503 no-responders status, returns `nats.ErrNoResponders` |
| `transport-errors/other.json` | the same command: the subscriber's connection holds the request, then the requester's connection closes while it waits, and the request returns `nats.ErrConnectionClosed` |

## Scrubbed command

```sh
go run ./loadtest envoy-capture scrub -in <raw-side-a-dir> -out loadtest/envoyload/testdata/captured -rules <private-rules-file>
```
