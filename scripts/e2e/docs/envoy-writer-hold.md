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
A missing directory, invalid manifest, missing binary, or digest mismatch exits 3 (`UNKNOWN`).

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

The output includes a dedicated `forced arrangements` section for the hooked `queued-work` arrangement and its `skip-stream-barrier` control.
Until that hooked arrangement is built and wired into the bundle, its absence yields `UNKNOWN` (exit 3) rather than a pass, and stock `queued-work` under `--fault skip-stream-barrier` is recorded without deciding the control.

Exit codes: `0` all required checks passed; `1` an assertion failed (or a fault control missed a required failure); `2` usage error; `3` unavailable resource, digest mismatch, missing/unknown case, or absent forced arrangements.
