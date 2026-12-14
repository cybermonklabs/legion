# Captured real-system fixtures (Side A)

These fixtures were captured by `loadtest/envoyload/spike.sh` in external Kubernetes Jobs on the build farm (`computeClass: build-nosandbox-c4d`, native Linux container runtime with cgroup v2) and scrubbed with `go run ./loadtest envoy-capture scrub` against a private rules file held outside the repository.
The `manager/` records come from the submitter, outside the pod, the `evaluator-*` files from a later run ("Later evaluator captures"), and `reads/` from a harness run ("A harness consumer page").
Private deployment names (bucket, cluster, node prefix, label domain, private registry host, issue key, and operator login) are replaced with numbered placeholders (`bucket-1`, `domain-1`, `host-1.example`, `identity-*`) recorded in `scrub-manifest.json`.
Wire captures (`*.wire`, `*.wire.gz`) and compressed profiles (`*.pb.gz`) are kept byte-exact (`audit/audit-advisories.wire.gz` is a lossless gzip of the 5,784,634-byte `audit-advisories.wire` capture, raw SHA-256 `1996ccf932877e8f7d2ab8091fc9ceea771965ac35521750dc0ea66092fd5315`, so every committed file stays under jj's 1 MiB snapshot limit).

## Capture runs

### Clean capture run (`mode: capture`)

- Job: `envoy-spike-spike-20261209-234456-fzbcm` (UID `e5bcbdae-5f9e-4332-b4b0-554013ab67b2`)
- Pod: `envoy-spike-spike-20261209-234456-fzbcm-zd5xm` (UID `3995220c-32c4-486a-8606-ecc900e95ee1`)
- Worker machine type (read from the node while the pod ran): `c4d-highmem-32`
- Admitted container image (the manager's server dry run of the placement, and the execution): worker image digest `sha256:f72a03358a4e594c3f0a4f6d9c922d013087a9770ddb8a80532e4f6cbe89d348`
- Baseline Envoy image: `ghcr.io/cybermonklabs/legion/envoy@sha256:2430ff9ba93d623bf9cd22ff89f3fe580ab14451f297771187e7119816fcf60a` (commit `9c715778818bddbafebc9b15e6ab5b11b8e246d4`)
- Software versions observed in the pod: `nats-server: v2.15.3`, PostgreSQL `18.7` with `pgvector` `0.8.7`, Prometheus `v3.16.0` (archive SHA-256 `68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34`, verified before unpack), `natscli@v0.5.2`
- Timing (UTC): created `2026-12-09T23:45:11Z`, started `2026-12-09T23:45:15.115675976Z`, ended `2026-12-09T23:59:51.668126347Z`, manager Job condition `Complete=True` (`CompletionsReached`)
- `kubernetes.io/pod/latencies/pod_first_ready`: `1.510315` s (sampled `2026-12-09T23:45:53.690165Z`)
- Spike self-checks: `166/166` passed, `0` critical failures, `0` errors (`VERDICT complete critical_failures=0 errors=0`).
  These are the checks `spike.sh` ran then; it now also runs `shape.raftz.server-<n>` for each server, which this run did not.
- Storage write and read-back: `capture.tgz` (`740,623` bytes, generation `1796860791211558`, SHA-256 `ab47ab0a55b65fe5133f312d5881862f5222cebbcabfa58130714f07ff2ced26`), `manifest.jsonl`, `checks.jsonl`, and `spike-complete.json` were written once via Cloud Storage JSON API with `ifGenerationMatch=0` and read back by pinned generation from the issue pod with matching SHA-256 digests.

### Failed-shape run (`mode: fail-shape`)

- Job: `envoy-spike-spike-fail-20261209-234456-wtlzb` (UID `6f3cfc46-b614-48de-ab51-e6aa69028d5c`)
- Worker machine type: `c4d-standard-4`
- Timing (UTC): created `2026-12-09T23:45:13Z`, failed `2026-12-09T23:45:46Z`, manager Job condition `Failed=True` (`BackoffLimitExceeded`, `failed: 2`)
- Purpose: captures the real manager failed-Job JSON (`manager/failed.json`) for `TestTheJudgeReadsEndedManagerJobRecords`.

## From a raw capture path to a fixture

The clean run's Job stored its whole capture as `capture.tgz`: every file under `capture/`, at the path that `spike.sh`'s header lists, and `manifest.jsonl`, which names each file's actual command, container, times, exit, size and SHA-256.
Each fixture below is one raw file of that archive, copied to its committed path and scrubbed; the `manager/` records alone come from outside it.
Each fixture is listed in `scrub-manifest.json` with its exact SHA-256 and byte count, and `TestNoCapturedFileNamesABucketOrAHost` checks each against its file.

The cluster's server n listens for clients on port `1422<n>`, serves its monitor on `1822<n>` and its profiles on `1922<n>` (`PORT`, `MON` and `PROF` in `spike.sh`).
Where a fixture's own content names its server, that server is `nats-0`, so its raw path is server 0's and its commands use ports `14220`, `18220` and `19220`.
Byte comparisons identify the node fixtures as `nats-0`'s end-of-run reads and the heap profiles as server 0's; the constant filesystem-type text also matches the other read points.
`<id>` is the answering server's id, read from its `/varz`.
`nats` stands for `/work/bin/nats --server nats://127.0.0.1:14220 --user capture-accepted --password test --inbox-prefix _INBOX.capture.natscli`, natscli built with `go install github.com/nats-io/natscli/nats@v0.5.2`.

| Fixture | Raw path in `capture.tgz` | Command as the run ran it |
| --- | --- | --- |
| `node/memory.current` | `node/nats-0/end/memory.current` | `cat /sys/fs/cgroup/memory.current` in container `nats-0` |
| `node/memory.stat` | `node/nats-0/end/memory.stat` | `cat /sys/fs/cgroup/memory.stat` in container `nats-0` |
| `node/io.stat` | `node/nats-0/end/io.stat` | `cat /sys/fs/cgroup/io.stat` in container `nats-0` |
| `node/cgroup-fs-type.txt` | `node/nats-0/end/cgroup-fs-type.txt` | `stat -fc %T /sys/fs/cgroup` in container `nats-0` (`cgroup2fs`) |
| `node/proc-io` | `node/nats-0/end/nats-server/io` | `cat /proc/<pid>/io` of `nats-server` in container `nats-0` |
| `node/proc-status` | `node/nats-0/end/nats-server/status` | `cat /proc/<pid>/status` of `nats-server` in container `nats-0` |
| `node/proc-stat` | `node/nats-0/end/nats-server/stat` | `cat /proc/<pid>/stat` of `nats-server` in container `nats-0` |
| `node/proc-net-tcp` | `node/driver/net/tcp-during-server-0.txt` | `cat /proc/net/tcp` in container `driver`, 8 s into server 0's raw capture block; one address is substituted ("A substitution after the scrub") |
| `nats/varz.json` | `nats/server-0/varz.json` | `curl -sS -m 30 --fail-with-body http://127.0.0.1:18220/varz`, after the three raw capture blocks |
| `nats/jsz-page-0.json`, `nats/jsz-page-1.json` | `nats/server-0/jsz-page-0.json`, `nats/server-0/jsz-page-1.json` | `curl -sS -m 30 --fail-with-body "http://127.0.0.1:18220/jsz?accounts=true&streams=true&consumers=true&config=true&offset=<i>&limit=1"` for `<i>` 0 and 1; page 1 holds no account, the end of the pages |
| `nats/raftz.json` | `nats/server-0/raftz.json` | `curl -sS -m 30 --fail-with-body http://127.0.0.1:18220/raftz`; its group's peers are `nats-1` and `nats-2`, so it is `nats-0`'s answer |
| `nats/heap.pb.gz` | `nats/server-0/heap.pb.gz` | `curl -sS -m 60 --fail-with-body http://127.0.0.1:19220/debug/pprof/heap` |
| `nats/heap-debug1.txt` | `nats/server-0/heap-debug1.txt` | `curl -sS -m 60 --fail-with-body "http://127.0.0.1:19220/debug/pprof/heap?debug=1"` |
| `audit/audit-advisories.wire.gz` | `audit/server-0/audit-advisories.wire` | `python3 -u spike/observe.py 14220 capture-audit '>' 3000`, started before the first JetStream API request and ended with `SIGTERM` 3 s after the markers arrived (losslessly gzipped; captures `ENVOY`, `NOJS`, error, sourced-stream `JetStream`-kind no-client, and marker advisories) |
| `audit/subsz-{ENVOY,SYS,NOJS,AUDIT}-{before,after}.json` | `audit/server-0/subsz-<account>-{before,after}.json` | `curl -sS -m 30 --fail-with-body 'http://127.0.0.1:18220/subsz?subs=1&acc=<account>&test=$JS.EVENT.ADVISORY.API'`, before the audit connection starts and after it subscribes |
| `audit/sys-varz.txt` | `audit/server-0/sys-varz.txt` | `/work/bin/nats --server nats://127.0.0.1:14220 --user capture-sys --password test request '$SYS.REQ.SERVER.<id>.VARZ' ''` |
| `audit/sys-varz.wire` | `audit/server-0/sys-varz.wire` | `python3 spike/raw-request.py 14220 capture-sys '$SYS.REQ.SERVER.<id>.VARZ' ''` |
| `audit/quiet-varz.json` | `nats/server-0/varz-quiet.json` | `curl -sS -m 30 --fail-with-body http://127.0.0.1:18220/varz` before the first JetStream API request (`api.total` 0, `api.inflight` absent) |
| `audit/busy-varz.json` | `nats/server-0/varz-busy/varz-0007.json` | one of the reads `curl -sS -m 5 http://127.0.0.1:18220/varz` repeats for about 4 s, with a 10 ms pause after each round of the three servers, beside `python3 spike/burst.py 14220 capture-accepted '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS' 3000` (`api.inflight = 24`) |
| `audit/slow-consumer.jsonl` | `audit/slow/slow.jsonl` | `/work/bin/spike-slow -url nats://127.0.0.1:14220 -user capture-audit -subject '>' -for 40s`, the program `go build -o /work/bin/spike-slow ./loadtest/envoyload/spike/slow.go` builds in `packages/envoy` (`SetPendingLimits(1, -1)`, recording `Dropped()` and `nats.ErrSlowConsumer`) |
| `audit/stream-add-sourced.txt` | `audit/no-client/stream-add-sourced.txt` | `nats stream add CAPTURE_SOURCED --source ENVOY_NOTIFICATIONS --storage memory --replicas 3 --defaults` |
| `natscli/backup.txt`, `natscli/backup.txt.stderr` | the same paths | `nats stream backup CAPTURE_BACKUP /work/capture/natscli/backup` |
| `natscli/restore.txt`, `natscli/restore.txt.stderr` | the same paths | `nats stream restore /work/capture/natscli/backup`, after `nats stream rm CAPTURE_BACKUP -f`: its one argument is the backup's directory, whose stream the restore names (`CAPTURE_BACKUP`, its first line) |
| `prometheus/alerts.json` | the same path | an HTTP GET of `http://127.0.0.1:19090/api/v1/alerts` by `spike/systems.py` (active `pending` and `firing` alerts; `/api/v1/alerts` omits inactive rules) |
| `prometheus/targets.json` | the same path | an HTTP GET of `http://127.0.0.1:19090/api/v1/targets` by `spike/systems.py` (active target `up` with live `lastScrape`) |
| `prometheus/rules.json` | the same path | an HTTP GET of `http://127.0.0.1:19090/api/v1/rules` by `spike/systems.py` (`inactive`, `pending`, and `firing` rule states) |
| `prometheus/identity.json`, `prometheus/version.txt` | the same paths | `spike/systems.py`'s record of the Prometheus `v3.16.0` archive it verified (the descriptor's identity, with the downloaded SHA-256 and size), and `<release>/prometheus --version` |
| `9c715778/listener.prom` | `baseline/listener.prom` | an HTTP GET by `spike/systems.py` of the descriptor's listener `metrics_url`, served by baseline image `9c715778`'s `envoy-listener` |
| `9c715778/dispatch.prom` | `baseline/dispatch.prom` | an HTTP GET by `spike/systems.py` of the descriptor's Dispatch `metrics_url`, served by baseline image `9c715778`'s `envoy-dispatch` |
| `9c715778/image-files.txt` | `baseline/image-files.txt` | `/work/bin/crane export <baseline image> /work/systems/baseline/image.tar`, then `tar -tf /work/systems/baseline/image.tar`: the listing of the uncompressed export (crane `v0.22.1`) |
| `manager/active.json` | none: the submitter's record | `kubectl -n builds get job/<clean-job> -o json` on the manager while `active: 1` |
| `manager/complete.json` | none: the submitter's record | `kubectl -n builds get job/<clean-job> -o json` on the manager after `Complete=True` |
| `manager/failed.json` | none: the submitter's record | `kubectl -n builds get job/<fail-job> -o json` on the manager after `Failed=True` (`BackoffLimitExceeded`) |
| `postgres.txt` | `postgres.txt` | each command after its `$ <command>` line: `initdb -D /work/pg/data -U postgres --auth=trust --no-sync`, `pg_ctl -D /work/pg/data -l /work/pg/server.log -o "-k /work/pg -c listen_addresses= -p 55432" -w start`, `psql -h /work/pg -p 55432 -U postgres -d postgres -v ON_ERROR_STOP=1 -c 'CREATE EXTENSION vector' -c "SELECT extversion FROM pg_extension WHERE extname = 'vector'" -c 'SELECT version()'` and `pg_ctl -D /work/pg/data -w stop`, each from `/usr/lib/postgresql/<version>/bin` |
| `storage/insert.{json,status}` | the same paths | `curl -sS -X POST -H @<(a fresh metadata token header) 'https://storage.googleapis.com/upload/storage/v1/b/$BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$OBJECT' --data-binary @<a small test body>` (HTTP 200) |
| `storage/get.{json,status}` | the same paths | `curl -sS -X GET -H @<(a fresh metadata token header) 'https://storage.googleapis.com/storage/v1/b/$BUCKET/o/$OBJECT?generation=<the insert's generation>'` (HTTP 200) |
| `storage/list.{json,status}` | the same paths | `curl -sS -X GET -H @<(a fresh metadata token header) 'https://storage.googleapis.com/storage/v1/b/$BUCKET/o?prefix=$PREFIX/storage-test/&delimiter=/'` (HTTP 200) |
| `storage/precondition-failed.{json,status}` | the same paths | the insert's `POST` again (HTTP 412) |
| `storage/missing-generation.{json,status}` | the same paths | `curl -sS -X GET -H @<(a fresh metadata token header) 'https://storage.googleapis.com/storage/v1/b/$BUCKET/o/$OBJECT?generation=1'` (HTTP 404) |

`$OBJECT` is `$PREFIX/storage-test/object.txt` under the attempt's results prefix.

## Later evaluator captures

The `evaluator-*` files are not from the spike's runs.
They are raw `/metrics` answers and frame transcripts of a later capture run (`captured_at` `2026-12-10T09:11:19Z`), which `evaluator-capture-manifest.json` describes: for each capture its file, the file read before it and its frame transcript where it has them, the port and command (`curl -sS http://127.0.0.1:<port>/metrics`), the listener build (the baseline image by digest, or the head by commit, with the binary's SHA-256) and the durable object it was stored as.

| Capture in `evaluator-capture-manifest.json` | Files |
| --- | --- |
| `baseline` | `evaluator-baseline-9c715778.metrics` (port `18300`, the baseline image's listener) |
| `head_normal` | `evaluator-head-normal-before.metrics`, `evaluator-head.metrics` and `evaluator-head-normal-transcript.json` (port `18301`, the listener of commit `9c3532b883880c1f5cdfbec207571c031cbe1e09`) |
| `head_count_at_send` | `evaluator-head-count-at-send-before.metrics`, `evaluator-head-count-at-send.metrics` and `evaluator-head-count-at-send-transcript.json` (port `18302`, the same commit's listener) |

`TestTheCountAtSendFaultHasIndependentEvidence` reads these files and checks that the manifest names them.

## A harness consumer page

`reads/013611-cluster-consumer-list-offset-0.json` is one `CONSUMER.LIST` reply, at offset 0, that the harness's consumer sampler stored unchanged on a three-server cluster.
It is the object `reads/013611-cluster-consumer-list-offset-0.json` under the results prefix of run `h-v-events-count-261213-171147-3fcc`, attempt `a7d901c4-e80f-433f-b069-0cc85bf9a1fb`, copied byte for byte: 330,042 bytes, SHA-256 `45ae0e1266204498fabf0d72a49f0b35ff5ed2422f30fd03f8ab5bc0a9e2eb06`.
It names no private value, so it was not scrubbed.
It holds 254 consumer infos of a total of 2,140, and two names in `missing` that the server's four-second gather left unanswered.
`TestConsumerPagingAtScaleOne2169` replays it.

## A substitution after the scrub

`envoy-capture scrub` replaces names of the kinds `host`, `bucket`, `domain` and `identity`, and no address.
`node/proc-net-tcp` named the driver pod's own private IPv4 address outside loopback; it is replaced by `192.0.2.19`, an address of the documentation range of RFC 5737, written as the kernel writes it (`130200C0`) in each of the nine sockets that named it.
Every loopback and unspecified address, every other address, and every port, state, queue, timer, uid and inode are as captured, and the file keeps its 21,000 bytes.
`scrub-manifest.json` records the file's SHA-256 after the substitution, and `TestNoCapturedSocketTableNamesAPrivateAddress` reads the table with the harness's own reader and refuses a private address in it.
No other fixture is changed after the scrub.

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

## Side B's baseline capture (`baseline-6cece6d2/`)

The `baseline` case of `loadtest/envoyload/capture.sh`, run by `runs/capture-baseline.yaml` in a builds Job through side A's external-test executor, against listener and Dispatch builds of commit `6cece6d2631cdcae657df24b08c873a9acc6e08d`, which the render resolved for `commit: baseline` as `git merge-base origin/main <harness commit>` (`../../README.md`, "Builds").

- Job: `envoy-harness-capture-baseline-261212-070055-192a-rwt8x` (UID `e692a756-33c5-497b-bd13-27dae743a3d7`), run `capture-baseline-261212-070055-192a`
- Pod: `envoy-harness-capture-baseline-261212-070055-192a-rwt8x-dvbjq` (UID `d89efe74-1b9a-48e2-b931-e946e9f4fd03`) on the build worker; Cloud Logging retained its node assignment, but the node was gone before its machine type was read
- Worker image: `worker-infra@sha256:46d485faf9aea294e64b007255f7c93d2f3844d90fa492f0497f37166a48d081`; harness commit `5ef72c4db263f120eefa30569bc88cd626bea718`
- Timing (UTC): created `2026-12-12T07:00:55Z`, attempt `2026-12-12T07:05:24.689884417Z` to `2026-12-12T07:07:10.597923311Z`, manager Job condition `Complete=True` (`CompletionsReached`); the run's record reads `complete` with no error
- Storage: `artifacts/baseline.tgz` (`112,670` bytes, generation `1797059228576904`, SHA-256 `210b1753d96a448749dd73e44ff254d9e5d7bfaa77bf7cd803876b2f79366607`), read back by the issue pod
- Scrubbed with `go run ./loadtest envoy-capture scrub -in <the unpacked baseline/> -out <dir> -rules <private rules file>`, the scrub of `capture_scrub.go` at `a2b24afe8c7c5cbb1f2d4ef7ba60fbeeae0ce135`, whose rule also removes the value of every upper-case setting whose name ends in `_TOKEN`, `_SECRET`, `_PASSWORD` or `_KEY`: `210` credentials removed and no other replacement; each file's path, bytes and SHA-256 are in `scrub-manifest.json` under `baseline-6cece6d2/`

The run file marks both builds `before_counters: true`, so the capture records the probe and each route those builds do not serve as absent, and holds the cluster, its users and the role sends of the listener and Dispatch before the two changes.

## Side B's head capture (`head-cc8799f4/`)

The `head` case of `loadtest/envoyload/capture.sh`, run by `runs/capture-head.yaml` through side A's external-test executor, against the listener, the probe and Dispatch built from the harness commit `cc8799f4f42dbe5807c923c186f34c4c2949458b`, the listener and the probe in their observation build.

- Job: `envoy-harness-capture-head-261212-082549-302e-k225f` (UID `38639242-eec9-4216-9aad-131b5b041cc4`), run `capture-head-261212-082549-302e`
- Pod: `envoy-harness-capture-head-261212-082549-302e-k225f-4dx22` (UID `30f6ff02-8fed-4091-baa7-6f82119ce097`) on the build worker; Cloud Logging retained its node assignment
- Worker image: `worker-infra@sha256:46d485faf9aea294e64b007255f7c93d2f3844d90fa492f0497f37166a48d081`
- Timing (UTC): created `2026-12-12T08:25:49Z`, attempt `2026-12-12T08:30:26.05808937Z` to `2026-12-12T08:39:39.026768686Z`, manager Job condition `Complete=True`; the run's record reads `complete` with no error
- Storage: `artifacts/head.tgz` (`1,904,002` bytes, generation `1797064774920322`, SHA-256 `3ac6950e417a2bce894138fe3b4051a3b2d9488ef1efa9d563bedb4c7f1a4df3`), read back by the issue pod
- Scrubbed with the command below and the private rules file, at `a2b24afe8c7c5cbb1f2d4ef7ba60fbeeae0ce135`: `2611` credentials removed and no other replacement

The capture holds every relay record kind, bind branch, `read_at_source` value, `move_kind` and listed cause, but two kinds of cause.
The first is `other` of `relay_start`, `run_replaced` and `relay_end`: it is the fallback of `listedCause` in `cmd/listener/relay_log.go`, which no input reaches.
The second is `forget` with cause `other`.
A run names that cause when it ends for one of three reasons, and each reason needs a fault the observation build does not have:

- the stream's identity was not read, which needs a fault in the stream read;

- a frame could not be published, which needs a fault in the publish;

- a message too large to relay could not be acknowledged, which needs a fault in the size check and in the acknowledgement.

A silent session gives `pause`, the cause of step `04-receipt-pause`.
The comparison applies one rule to a `forget` of every cause, so `forget` with cause `other` stays uncaptured, and a unit row checks it on the captured `forget` of that step with only its cause changed.

## Side B's contract capture (`contract-2999a369/`)

The `contract` case of `loadtest/envoyload/capture.sh`, run by `runs/capture-contract.yaml` through side A's external-test executor at the harness commit `2999a36956be97c70950027fa4d2560259b30ea6`: the inherited J1 to J10 test with its API proof sink, the producer's capture helpers and `TestCaptureConsumerContractShapes`, each against the Job's own Postgres and NATS.

- Job: `envoy-harness-capture-contract-261212-080754-fd61-dzqhf` (UID `3d16a900-6c79-4dc8-8e60-78cf4aefb6fe`), run `capture-contract-261212-080754-fd61`
- Pod: `envoy-harness-capture-contract-261212-080754-fd61-dzqhf-jgzd4` (UID `9a929b64-dcae-41a0-a0f2-f91faa7ed1e9`) on the build worker; Cloud Logging retained its node assignment
- Worker image: `worker-infra@sha256:46d485faf9aea294e64b007255f7c93d2f3844d90fa492f0497f37166a48d081`
- Timing (UTC): created `2026-12-12T08:07:54Z`, attempt `2026-12-12T08:12:20.115178072Z` to `2026-12-12T08:19:16.418221549Z`, manager Job condition `Complete=True`; the run's record reads `complete` with no error
- Storage: `artifacts/contract.tgz` (`6,763,615` bytes, generation `1797063554020316`, SHA-256 `29212bc1330408c56a32df9c7aa3fdb5d566c7178a9ff0d231f8186d45cb1085`), read back by the issue pod
- Scrubbed with the command below and the private rules file, at `a2b24afe8c7c5cbb1f2d4ef7ba60fbeeae0ce135`: `78` credentials removed and no other replacement
- Not committed: the 876 `/metrics` answers of the API proof export under `metrics/` (34 MiB), which stay in `artifacts/contract.tgz`; `api-proof.jsonl.gz` names each by its path and SHA-256
- Committed of those: `metrics/000871.prom.gz` and `metrics/000872.prom.gz` (24,166 bytes together), the J9 restart's old cut and closing cut, which side B's J9 completeness copies read in `TestAPIProofRequiresEveryNativeCaseAndArtifact`
- Changed after the scrub: `census-new-incarnation-absent.prom.gz` holds the bytes of `census-record-loss/2-new-incarnation-before-its-first-fetch.prom.gz` of the same capture, the record-only loss's scrape before its first fetch, which serves no U, baseline sequence or baseline time; the capture test at that commit wrote the full erasure's scrape under that name, and `capture_contract_test.go` now copies the record-only loss's

## Large files of side B's captures

A file of side B's captures larger than 64 KiB is stored losslessly gzipped (`gzip -n -9`) as `<name>.gz`, so the captures stay small and every committed file stays under jj's 1 MiB snapshot limit.
Its entry in `scrub-manifest.json` gives the gzip's bytes and SHA-256, and `gzip_of` gives the bytes and SHA-256 of the scrubbed file it holds.

## Scrubbed command

Side B's three captures were scrubbed with the scrub of `capture_scrub.go` at `a2b24afe8c7c5cbb1f2d4ef7ba60fbeeae0ce135`, whose rule also removes the value of every upper-case setting whose name ends in `_TOKEN`, `_SECRET`, `_PASSWORD` or `_KEY`.

```sh
go run ./loadtest envoy-capture scrub -in <raw-side-a-dir> -out loadtest/envoyload/testdata/captured -rules <private-rules-file>
```
