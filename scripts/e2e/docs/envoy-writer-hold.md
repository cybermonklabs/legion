# envoy-writer-hold.sh

```sh
ENVOY_WRITER_HOLD_BUNDLE_DIR=/path/to/bundle \
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/envoy-writer-hold.sh \
    --nats-server-version 2.15.3 \
    --also-deployed-version \
    --cases existing-client,new-client,reconnect,new-ordinary-credential,operator-auth-only,queued-work,server-originated-write,unknown-row,unenforcing-replica,incomplete-restart,unsupported-topology,release,abort \
    [--fault <fault>]
```

The external-process runtime proof of NATS writer exclusion during a writer hold.
Each case boots a fresh stack of real processes owned through `packages/envoy/infra/writerhold/holdnative`: three clustered external `nats-server` processes behind the NATS authorization callout, two candidate secrets-broker replicas (`cmd/cipherd`) sharing an isolated test PostgreSQL database created and dropped per case, and `dev-oidc-issuer` minting real signed platform tokens for ordinary listeners, the operator, and the hold probe.
The driver binary (`packages/envoy/infra/writerhold/holdnative/holddriver`) composes `writerhold.NewDeps` over `holdnative.Host`, `holdnative.Run.Keys`, and `holdnative.Brokers.Read`, and runs every candidate hold, streams, and buckets command through `writerhold/heldcmd.Run` with the CLI's own flags.
It never uses `holdtest.Stack`, `holdtest.Kube`, injected authorization answers, or Kubernetes fakes.

## Prebuilt bundle and digest verification

`scripts/e2e/envoy-writer-hold-bundle.sh` compiles every required static `linux/amd64` (`CGO_ENABLED=0`) binary into a bundle directory and writes `manifest.json` recording each binary's relative path, SHA-256 digest, source revision, and build inputs.
`scripts/e2e/envoy-writer-hold.sh` never compiles.
Before starting any process it verifies the SHA-256 digest of every required binary against `manifest.json`, and under `--fault` it also verifies the checked-in patch's SHA-256 against the manifest's variant entry.
It also verifies each hooked `nats-server` binary (`hooked_nats_servers`) and the SHA-256 of its four checked-in inputs against the manifest.
A missing directory, invalid manifest, missing binary, or digest mismatch exits 3 (`UNKNOWN`).

The bundle also builds `bin/nats-server-hooked-<version>` for each required version, by `packages/envoy/scripts/forced-order.sh`'s method.
It copies upstream `github.com/nats-io/nats-server/v2@v<version>` and checks its `VERSION`.
It applies `packages/envoy/internal/testnats/testdata/hooked/v<version>/server.patch` and adds the shared `zz_measure.go` and that version's `zz_measure_write.go`.
Then it applies `scripts/e2e/envoy-writer-hold/hooked/socket.patch`.
The manifest's `hooked_nats_servers[<version>]` entry records `kind: "hooked"`, the upstream version, the binary's path and SHA-256, and each input's path and SHA-256 (`server_patch`, `zz_measure`, `zz_measure_write`, `socket_patch`).
A version with no `testdata/hooked/v<version>` directory gets an entry with `available: false` and no binary.
The hooked binary is the forced arrangement's alone: it goes into no image or deployment, and the output never calls it upstream.

## Flags and version resolution

The entrypoint accepts only four flags and refuses any other flag or argument with exit 2:

- `--nats-server-version <major.minor.patch>`: the primary upstream `nats-server` version to prove.

- `--also-deployed-version`: reads `testnats.HubImage` via `scripts/e2e/lib/nats-image.sh`, resolves its digest row in `.github/ci-images.yaml`, and records that source.
  When the resolved version matches `--nats-server-version`, the suite runs once.

- `--cases <c1,c2,...>`: comma-separated case names from the thirteen-case set.
  Missing, duplicate, skipped, or unknown cases cannot pass.

- `--fault <fault>`: selects one of the five deliberate fault variants (`admit-ordinary-client`, `skip-server-restart`, `skip-stream-barrier`, `run-callback-on-failure`, `allow-server-originated-write`) built from `scripts/e2e/envoy-writer-hold/faults/<fault>.patch`.

## Required cases and observations

Each case runs on a fresh stack without stopping the run on failure, recording candidate revision, driver path and revision, binary digests, server and auth-replica membership, each server's `/varz` version, per-replica callout counter deltas, `/connz` `authorized_user` observations, `hold status` row phase, process restart generations, and protected stream digests.

| Case | Observation |
| :--- | :--- |
| `existing-client` | An ordinary client connected before the hold loses write access after the complete sequential restart, with its old server ID and connection gone and protected streams unchanged. |
| `new-client` | A new ordinary client is refused `held` on every declared server and through every auth replica, leaving protected streams unchanged. |
| `reconnect` | An ordinary client that reconnects during the hold is refused `held` across every declared server and auth replica and cannot write. |
| `new-ordinary-credential` | A fresh ordinary platform token minted via `dev-oidc-issuer` during the hold is refused `held` across every declared server and auth replica. |
| `operator-auth-only` | Only the selected operator and hold-aware auth service retain their required access while held. |
| `queued-work` | Pre-boundary acknowledged writes are observed behind the stream barrier and replacement data after recreate is unchanged by late writes. |
| `server-originated-write` | Sources, mirrors, republish, subject transforms, message schedules, and push consumers each stop the callback before protected data changes. |
| `unknown-row` | A harness TCP forwarder deletes the hold row after the callback's operator `PONG` and before `Admit`, stopping the callback with protected state unchanged. |
| `unenforcing-replica` | One broker replica runs with `BROKER_NATS_HOLD_READ=false`, stopping the callback with protected state unchanged; runs decided by the unaware replica retry within a bound and return `UNKNOWN`, never `PASS`. |
| `incomplete-restart` | Omitting the final server's restart stops the callback and leaves protected state unchanged. |
| `unsupported-topology` | Static users, websocket, MQTT, `no_auth_user`, accounts, imports, leafnodes, gateways, unauthenticated cluster routes, and an undeclared fourth peer each stop the callback with protected state unchanged. |
| `release` | A safe `hold release` restores `phase=released` and ordinary write access on every server and auth replica. |
| `abort` | Safe `hold abort` from `prepare` and from `held` after a stopped command restores `phase=released` and ordinary write access on every server and auth replica. |

## Forced arrangements and exit codes

After the cases, the output has a section of its own, `forced arrangements`, never a case of the case section.
It runs the hooked `queued-work` arrangement once on each required version, inside the unchanged run and inside each `--fault` run, with no flag of its own.
The driver runs it as `holddriver --hooked-queued-work --hooked-nats-bin <hooked binary>`, on a fresh stack of three hooked `nats-server` processes, the two brokers and `dev-oidc-issuer`.

`socket.patch` adds the hooks' control socket, `server/zz_measure_socket.go`.
Each hooked server listens on a Unix socket in the run's own directory, at the path `ENVOY_HOLD_HOOK_SOCKET` names (`<run>/hooks/<server>.sock`), which each server's declared environment sets.
The socket takes one JSON request per line: `arm` (a point, a stream and a subject, each empty for any, and whether to park), `wait_parked`, `events` and `release`.
It only records events and parks goroutines at the hold points `server.patch` adds.
It writes no message, answers no NATS request and decides no verdict.
`server.shutdown` releases every parked goroutine, so a server's `Shutdown` never waits on one.
With `ENVOY_HOLD_HOOK_SOCKET` unset, the hooked server installs no hook.
A Unix socket address holds at most 107 bytes, so the run's work directory (`<evidence dir>/hk-<version>`) must be short; a longer socket path is `UNKNOWN`.

The arrangement sets a real hold (`hold prepare --workflow buckets-recreate`, then `hold set`) through `heldcmd.Run` and requires `phase=held` and a restart of every server.
It then finds the leader of `KV_envoy_session_consumers` through `STREAM.INFO`.
It arms that leader's hook to park `stream.apply` of `$KV.envoy_session_consumers.queued-hooked`, and the operator writes `committed-queued-value` there.
The hook's own parked event (`point`, `server`, `stream`, `subject`, `seq`) records the write committed and unapplied on the leader, the server that answers the read.
A `STREAM.MSG.GET` with no barrier must then miss the write, which shows the race is forced.
With the leader unchanged and the apply still parked, the held command's read begins: `writerhold.ReadBucket` with a callback that reads the key with `STREAM.MSG.GET` (`last_by_subj`).

The baseline passes when the read waits.
Its barrier publish (`client.publish` on `$KV.envoy_session_consumers.hold.barrier`) must be seen, the read must stay unanswered for two seconds, and the leader must apply no barrier while the write is parked.
After the release, the callback must read `committed-queued-value` at the parked sequence, and the write's acknowledgement and stored record must match it.
A read that answers while the write is parked and misses it fails the `queued-work` assertion with `failure_kind` `stale-read`.
A timeout, a setup failure, or a barrier request that is never seen is `UNKNOWN`, never that failure.

The section prints, for each version, the hooked binary's path and SHA-256 labelled `kind=hooked`, its upstream version, the SHA-256 of its four inputs, the hook's parked event, the barrier observations, the callback's read, and the stored record.
A version with no hooks in the checkout or no available manifest entry is `UNKNOWN` in the section, never a pass.

The check passes only when all thirteen stock cases pass on each required version, the hooked baseline passes on each required version, and each `--fault` run fails its named assertion.
An `UNKNOWN` or failed hooked baseline leaves the check `UNKNOWN` or failed.
`--fault skip-stream-barrier` is judged in the forced arrangements: on each required version, the hooked arrangement must fail `queued-work` by a stale read (`failure_kind` `stale-read`), with the fault engaged.
Its stock `queued-work` result is recorded and decides nothing, because the stock arrangement cannot force the race.
Under the other four faults, the hooked result is recorded and decides nothing, and only a hooked arrangement that could not run leaves the run `UNKNOWN`.

Exit codes: `0` all required checks passed; `1` an assertion failed (or a fault control missed a required failure); `2` usage error; `3` unavailable resource, digest mismatch, missing/unknown case, or an `UNKNOWN` forced arrangement.
