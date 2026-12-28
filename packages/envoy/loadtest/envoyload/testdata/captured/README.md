# Captured real-system fixtures (Side A)

These fixtures were captured by `loadtest/envoyload/spike.sh` in external Kubernetes Jobs on the build farm (native Linux container runtime with cgroup v2) and scrubbed with `go run ./loadtest envoy-capture scrub` against a private rules file held outside the repository.
The `manager/` records come from the submitter, outside the pod, the `evaluator-*` files from a later run ("Later evaluator captures"), and `reads/`, `run-9c715778-20261227/` and `drive-logs/` from harness runs ("A harness consumer page", "A whole record of the baseline build", "The drives' log lines").
Private deployment names (bucket, cluster, node prefix, label domain, private registry host and image path, issue key, operator login, submitter account, session, queues, compute class and storage class) are replaced with numbered placeholders (`bucket-1`, `domain-1`, `host-1.example`, `identity-*`) recorded in `scrub-manifest.json`.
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
`nats` stands for `/work/bin/nats --server nats://127.0.0.1:14220 --user capture-accepted --password <removed> --inbox-prefix _INBOX.capture.natscli`, natscli built with `go install github.com/nats-io/natscli/nats@v0.5.2`.

| Fixture | Raw path in `capture.tgz` | Command as the run ran it |
| --- | --- | --- |
| `node/memory.current` | `node/nats-0/end/memory.current` | `cat /sys/fs/cgroup/memory.current` in container `nats-0` |
| `node/memory.stat` | `node/nats-0/end/memory.stat` | `cat /sys/fs/cgroup/memory.stat` in container `nats-0` |
| `node/io.stat` | `node/nats-0/end/io.stat` | `cat /sys/fs/cgroup/io.stat` in container `nats-0` |
| `node/cgroup-fs-type.txt` | `node/nats-0/end/cgroup-fs-type.txt` | `stat -fc %T /sys/fs/cgroup` in container `nats-0` (`cgroup2fs`) |
| `node/proc-io` | `node/nats-0/end/nats-server/io` | `cat /proc/<pid>/io` of `nats-server` in container `nats-0` |
| `node/proc-status` | `node/nats-0/end/nats-server/status` | `cat /proc/<pid>/status` of `nats-server` in container `nats-0` |
| `node/proc-stat` | `node/nats-0/end/nats-server/stat` | `cat /proc/<pid>/stat` of `nats-server` in container `nats-0` |
| `node/proc-net-tcp` | `node/driver/net/tcp-during-server-0.txt` | `cat /proc/net/tcp` in container `driver`, 8 s into server 0's raw capture block; one address is substituted ("Substitutions after the scrub") |
| `nats/varz.json` | `nats/server-0/varz.json` | `curl -sS -m 30 --fail-with-body http://127.0.0.1:18220/varz`, after the three raw capture blocks |
| `nats/jsz-page-0.json`, `nats/jsz-page-1.json` | `nats/server-0/jsz-page-0.json`, `nats/server-0/jsz-page-1.json` | `curl -sS -m 30 --fail-with-body "http://127.0.0.1:18220/jsz?accounts=true&streams=true&consumers=true&config=true&offset=<i>&limit=1"` for `<i>` 0 and 1; page 1 holds no account, the end of the pages |
| `nats/raftz.json` | `nats/server-0/raftz.json` | `curl -sS -m 30 --fail-with-body http://127.0.0.1:18220/raftz`; its group's peers are `nats-1` and `nats-2`, so it is `nats-0`'s answer |
| `nats/heap.pb.gz` | `nats/server-0/heap.pb.gz` | `curl -sS -m 60 --fail-with-body http://127.0.0.1:19220/debug/pprof/heap` |
| `nats/heap-debug1.txt` | `nats/server-0/heap-debug1.txt` | `curl -sS -m 60 --fail-with-body "http://127.0.0.1:19220/debug/pprof/heap?debug=1"` |
| `audit/audit-advisories.wire.gz` | `audit/server-0/audit-advisories.wire` | `python3 -u spike/observe.py 14220 capture-audit '>' 3000`, started before the first JetStream API request and ended with `SIGTERM` 3 s after the markers arrived (losslessly gzipped; captures `ENVOY`, `NOJS`, error, sourced-stream `JetStream`-kind no-client, and marker advisories) |
| `audit/subsz-{ENVOY,SYS,NOJS,AUDIT}-{before,after}.json` | `audit/server-0/subsz-<account>-{before,after}.json` | `curl -sS -m 30 --fail-with-body 'http://127.0.0.1:18220/subsz?subs=1&acc=<account>&test=$JS.EVENT.ADVISORY.API'`, before the audit connection starts and after it subscribes |
| `audit/sys-varz.txt` | `audit/server-0/sys-varz.txt` | `/work/bin/nats --server nats://127.0.0.1:14220 --user capture-sys --password <removed> request '$SYS.REQ.SERVER.<id>.VARZ' ''` |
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

## A whole record of the baseline build

`run-9c715778-20261227/` holds the record that `runs/h-v-job-9c715778.yaml` stored against the listener and Dispatch of the baseline image (commit `9c715778818bddbafebc9b15e6ab5b11b8e246d4`), with the harness at commit `5e01a7f5344f3476955a60743bf34a8832c6c18f`.
It is run `r6-job-9c715778-1227-2220`, attempt `d1d00121-a457-4d23-8f69-000ed104477e`, which the `envoy-judge -check h-v-job` of that harness commit passed.
Two private values in it are replaced, by placeholders of these files alone: `identity-1` is the issue key, once in each of `started.json` and `results.json`, and `identity-2` is the storage class of the NATS servers' volumes, once in `results.json` ("Substitutions after the scrub").
`results.json.gz` and `events-0.jsonl.gz` are lossless gzips of the scrubbed files.

| File | As stored | Scrubbed | Committed |
| --- | --- | --- | --- |
| `started.json` | 2,841 bytes, SHA-256 `1f32e44803e9fac5f700aacfedbf62da1bd49af19d594d77d5d53f93997e90dd` | 2,841 bytes | the scrubbed file |
| `events-0.jsonl.gz` | 436 bytes, SHA-256 `9d84832532839a7b3ddd28eb5ec811398db0ff488f822725d16f8179883a60ec` | the same bytes | 288 bytes |
| `results.json.gz` | 11,300,727 bytes, SHA-256 `f4032a2116b3d0cbe0bc422cff1515562eb8b2b39bdea46e8955b9987498a5b4` | 11,300,724 bytes, SHA-256 `37365f4cf8143a7cbf02e4a1f2dd1c5485bf6857a606827a08194f6e4f30a072` | 921,945 bytes |

`TestTheRunRecordHoldsEveryCountAndTimeOfR3` reads the record against `results-v1.schema.json`.

## The drives' log lines

`drive-logs/<drive>.txt` holds, for each drive whose reads are log lines, the lines that the drive's record names, whole and in time order, from the output that the harness stored of the listener or Dispatch.
All but `role_lane_refused_revoked.txt` are from run `r4-drive-events-1227-134559` of `runs/h-v-drive-events.yaml`, attempt `b05bca85-46f4-4cb2-ad35-4bea3b178730`, with the harness and both programs at commit `613c06fa47abdfef14c1c16120b646b7d1d80273`, which `envoy-judge -check h-v-drive-events` passed.
`role_lane_refused_revoked.txt` is from the row `NATS takes each change` of `TestTheRoleLaneDriveNeedsEachOfItsChangesToTakeEffect`, since that run's record names no line of NATS's refusals.
Its listener is the one `cmd/listener` builds, with a self-health probe every 250 ms in place of every 30 seconds, and its NATS server is the one the tests embed.
The scrub found no private value in the run's lines, and the test's hold none, so they are all as the programs wrote them.
The directory is not named `logs`, because the repository's `.gitignore` ignores each directory of that name.
`TestEachDriveParsesItsCapturedLogLines` finds each drive's pass read in them.

## Substitutions after the scrub

`envoy-capture scrub` replaces names of the kinds `host`, `bucket`, `domain` and `identity`, and no address.
`node/proc-net-tcp` named the driver pod's own private IPv4 address outside loopback; it is replaced by `192.0.2.19`, an address of the documentation range of RFC 5737, written as the kernel writes it (`130200C0`) in each of the nine sockets that named it.
Every loopback and unspecified address, every other address, and every port, state, queue, timer, uid and inode are as captured, and the file keeps its 21,000 bytes.
`scrub-manifest.json` records the file's SHA-256 after the substitution, and `TestNoCapturedSocketTableNamesAPrivateAddress` reads the table with the harness's own reader and refuses a private address in it.

The three `manager/` records named six values that the private rules file did not declare.
`identity-9` replaces the submitter's account, the value of the `submitter-account` label of the Job and of its pod template, twice in each file.
`identity-10` replaces the worker image's repository path below the registry's project, five times in each file.
`identity-11` replaces the local queue's name, twice in each file, and `identity-12` the cluster queue's name, once in each file.
`identity-13` replaces the submitting session's id, the value of two `omp-session` labels and of the `SESSION` environment entry, three times in each file.
`identity-14` replaces the compute class of the node, the value of the pod's `cloud.google.com/compute-class` node selector, once in each file.
`scrub-manifest.json` counts those replacements and records each file's size and SHA-256 after them.

`run-9c715778-20261227/results.json.gz` named the storage class of the NATS servers' volumes (`cluster.store_volume.storage_class`), which `identity-2` of those files replaces once.

`envoy-capture scrub` refuses an account, a session, a queue or a class that is no placeholder, and `TestNoCapturedFileNamesABucketOrAHost` holds every committed fixture to the scrub's refusals.
No other fixture is changed after the scrub.

## Scrubbed command

```sh
go run ./loadtest envoy-capture scrub -in <raw-side-a-dir> -out loadtest/envoyload/testdata/captured -rules <private-rules-file>
```
