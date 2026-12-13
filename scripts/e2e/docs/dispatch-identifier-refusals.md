# dispatch-identifier-refusals.sh and dispatch-identifier-refusals-recovery.sh

- `dispatch-identifier-refusals.sh`

  Drives `TestIdentifierRefusalsLive` (`packages/envoy/cmd/dispatch/identifier_refusals_e2e_test.go`, build tag `e2e`) over real `envoy-dispatch` and native `envoy-listener` processes for the warning release `W`, the exact incorporated main control `B`, and the candidate head `H` (or unmodified production `P`).
  Each role runs on an isolated PostgreSQL database (`storetest.Empty`), a real `nats-server` (`testnats.Start`) with provisioned buckets and stream, `dev-oidc-issuer` code-flow sign-in and verified Dispatch listener identity (`ENVOY_DISPATCH_PRINCIPAL`), a local TLS front door, a counting/fault-injecting listener HTTP proxy, a frame-safe NATS proxy between the listener and `nats-server`, a stub broker behind a front that counts token introspections apart from credential relays, a GitHub stand-in, and an isolated S3 stand-in.
  Entries that call a test-hook route run on a separate NATS-less stack of the same role with `DISPATCH_TEST_HOOKS=1`.
  Shared row stacks have no GitHub App key.
  Builders that need the GitHub stand-in call `registerIdentifierGitHubEntries(ids ...string)` from `init()`.
  Each declared entry gets fresh App-enabled stacks; the harness waits for the rate reading at startup, then fails any group that reaches its next 10-minute reading.
  Before the first case, the harness holds each stack's real `architecture-import`, `delivery-reconcile`, `ci-reconcile`, and `webhook-redelivery` lease.
  Quiesce waits for unsettled live documents, outbox work, in-flight GitHub stand-in calls, and the native listener durable to drain.
  Probe diffs name each new stream message by stream, sequence, and subject, and each new GitHub call by method, path, and status.
  Never boots `W` on a database migrated beyond `W`.
  For `fetchHolderLiveness`'s nil-Envoy claim 503 branch where normal `cmd/dispatch` startup defaults an empty `ENVOY_URL` to `defaultEnvoyURL`, the wrapper also builds one separately labelled API-host harness executable per revision (from `packages/envoy/cmd/dispatch/testdata/identifier-refusals/apihost/main.go.txt` against that revision's own `routes.BuildAppContext`/`routes.New` production code with `EnvoyURL` empty); it is always labelled as an API-host harness against the named revision, never `cmd/dispatch` or a serving image.
  Because first-stage `actorWithOriginLineFeeds` (`W` `internal/dispatch/api/server.go:1822,1886-1901`) already normalizes CRs in `actor.origin.session_title` to LF, complete and production modes also build a separately identified pre-first-stage seeding build (normal `cmd/dispatch` at `02efb736c39624d5fc8333c724dfe20a36082655`, where `bearerSessionActor` at `server.go:1745-1803` stored raw origin titles verbatim) to write historical CR-bearing origin-title claims through the real claim routes before `W` upgrades and writes the lone-CR holder-ID claims; in production mode, both seeders write only the isolated fixture database and are never compared roles.

- `dispatch-identifier-refusals-recovery.sh`

  Submits a reviewed `builds-linux` Job that runs the exact signed recovery image `R` (or an explicitly labelled recovery-route rehearsal image) unmodified as a co-located container executing `/usr/local/bin/envoy-dispatch` against an isolated PostgreSQL sidecar on the pod's loopback test network.
  Creates and drops only its own isolated database, verifies `versions` and `/healthz` commit identity, exercises `W`-seeded and `H`-written key replays, records the running container `imageID` and signed-index membership digest, and uploads the complete evidence tarball to Cloud Storage.

## Invocation

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [DISPATCH_COMMIT=<40-hex>] [DISPATCH_CLI=<bin/dispatch.ts>] \
  [BASE_BIN=<envoy-dispatch>] [BASE_COMMIT=<40-hex>] [BASE_CLI=<bin/dispatch.ts>] \
  [WARNING_BIN=<envoy-dispatch>] [WARNING_COMMIT=<40-hex>] [WARNING_CLI=<bin/dispatch.ts>] \
  [LISTENER_BIN=<envoy-listener>] [BASE_LISTENER_BIN=<envoy-listener>] [WARNING_LISTENER_BIN=<envoy-listener>] \
  [APIHOST_BIN=<apihost-harness>] [BASE_APIHOST_BIN=<apihost-harness>] [WARNING_APIHOST_BIN=<apihost-harness>] \
  [PRESTAGE_SEED_BIN=<prestage-envoy-dispatch>] \
  [ISSUER_BIN=<dev-oidc-issuer>] \
  [WARNING_ONLY=1 | PRODUCTION_MODE=1] \
  [IDENTIFIER_REFUSALS_GO_TEST_RUN=<anchored non-proof dev selector>] \
  [IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT=<positive Go duration>] \
  [IDENTIFIER_REFUSALS_EVIDENCE_DIR=<dir>] \
  bash scripts/e2e/dispatch-identifier-refusals.sh
```

```sh
bash scripts/e2e/dispatch-identifier-refusals-recovery.sh \
  --recovery-image <ref>@sha256:<64 hex> \
  --recovery-commit <40-hex> \
  [--recovery-index-digest sha256:<64 hex>] \
  [--role recovery|rehearsal] \
  --head-commit <40-hex> \
  [--warning-commit <40-hex>] \
  --namespace <namespace> [--kubeconfig <path>] \
  --node-selector <key=value> \
  --label <key=value> --annotation <key=value> \
  --out gs://<bucket>/<prefix> [--dry-run]
```

## Remote commands

Focused one-entry development loop (explicitly non-proof; builds `W` from `--second-ref` and `B`/`H` from the checkout):

```sh
bash "$REMOTE" --ref <sha> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux \
  --sh 'bun install --frozen-lockfile && IDENTIFIER_REFUSALS_GO_TEST_RUN="^TestIdentifierRefusalsLive$/(warning-build|refusal-build)/issue-labels-create-v1/" LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/live-labels.log"
```

No-build-tag comparator, layered scanner, and fixture-parser tests (CI runs these on every pull request):

```sh
bash "$REMOTE" --ref <sha> --namespace builds-linux --project linux \
  --go packages/envoy ./cmd/dispatch \
  --run '^(TestIdentifierComparisonsRejectUnexplainedValues|TestIdentifierRefusalParsersReadCapturedOutput)$' \
  --count 1 -v --out "$TMPDIR/process/unit-parsers-compare.log"
```

Warning-release prerequisite mode (`WARNING_ONLY=1`; default `go test -timeout 2h`, `--one-shot` on-demand with `--deadline 9000` for test plus build/setup):

```sh
bash "$REMOTE" --ref <tests-head> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux --one-shot --deadline 9000 \
  --sh 'bun install --frozen-lockfile && LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" WARNING_COMMIT=6cece6d2631cdcae657df24b08c873a9acc6e08d WARNING_ONLY=1 bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/warning-only.log"
```

Complete before-merge proof (no development selector; `--pr-base main` supplies `H`'s exact incorporated main as `B`; default `go test -timeout 9h`, `--one-shot` on-demand with `--deadline 36000` within the 43,200 s ceiling):

```sh
bash "$REMOTE" --ref <pushed-head> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux --pr-base main --one-shot --deadline 36000 \
  --sh 'bun install --frozen-lockfile && LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/full-proof.log"
```

Production check against unmodified serving commit `P` (no `--pr-base`; default `go test -timeout 4h`, `--one-shot` on-demand with `--deadline 16200`):

```sh
bash "$REMOTE" --ref <P> --namespace builds-linux --project linux --one-shot --deadline 16200 \
  --sh 'bun install --frozen-lockfile && LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" PRODUCTION_MODE=1 bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/production.log"
```

## Inputs and verdict contract

- `LEGION_TEST_PG_DSN` — required loopback PostgreSQL server checked through [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh).

- `DISPATCH_BIN`, `DISPATCH_COMMIT`, `DISPATCH_CLI`, `LISTENER_BIN`, `APIHOST_BIN` — head `H` (or production `P`) binaries, CLI, and separately labelled nil-Envoy API-host harness executable.
  When omitted, the wrapper builds `envoy-dispatch`, `envoy-listener`, and the per-revision API-host harness from the checkout stamped with `main.buildCommit` and `internal/buildversion.commit`.
  The API-host harness is labelled as an API-host harness against the named revision, never `cmd/dispatch` or a serving image.

- `BASE_BIN`, `BASE_COMMIT`, `BASE_CLI`, `BASE_LISTENER_BIN`, `BASE_APIHOST_BIN` — exact incorporated main control `B` (including its per-revision API-host harness).
  Never defaults to `W`; missing inputs fail before any test starts.

- `WARNING_BIN`, `WARNING_COMMIT`, `WARNING_CLI`, `WARNING_LISTENER_BIN`, `WARNING_APIHOST_BIN` — historical warning release `W` (default `WARNING_COMMIT=6cece6d2631cdcae657df24b08c873a9acc6e08d`, including its per-revision API-host harness).
  Built from `RT_SECOND_ROOT` when its `HEAD` matches or from `git archive`.

- `PRESTAGE_SEED_BIN` — optional prebuilt pre-first-stage `envoy-dispatch` seeding binary at `02efb736c39624d5fc8333c724dfe20a36082655` (`4dd31079^1`).
  When omitted in complete and production modes, the wrapper fetches that exact commit by SHA if not already local, builds `./cmd/dispatch`, and records it separately under `seeding_builds.pre_first_stage_dispatch` (never as W/B/H/P or a serving proof).
  In production mode, the wrapper also builds `WARNING_APIHOST_BIN` at `WARNING_COMMIT` as an isolated fixture-DB writer only (`seeding_builds.warning_apihost_seeder`, with `roles.W` remaining `null`).

- `IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT` — positive Go duration passed to `go test -timeout`, printed in the run header and recorded in `manifest.json`.
  Defaults by mode: `2h` (`warning-only`), `9h` (`complete`), `4h` (`production`); runs with `IDENTIFIER_REFUSALS_GO_TEST_RUN` follow the same per-mode defaults unless explicitly overridden.

- Verdict — [`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh) and [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh) enforce that `TestIdentifierRefusalsLive` prints `--- PASS` and that zero `FAIL` or `SKIP` lines appear.

Each HEAD is paired with a GET on the same stack.
The HEAD body must be empty, its status must match the paired GET's status, and its `Content-Length` presence must equal the paired GET's `Content-Length` presence.
When both carry `Content-Length`, the HEAD length must match the paired GET body length; a builder may declare `HeadVolatileTimestamps` for JSON paths whose server-time values the request cannot fix, each bound to a request-window timestamp inside the paired GET's operation window, recording `derived-head-content-length` with the declared paths and window.
When both omit `Content-Length` (for responses that overflow Go's 2048-byte `bufferBeforeChunkingSize` before handler return, so the paired GET is chunked), the check records `head-content-length-absent` with the paired GET's body length and `Transfer-Encoding`.
HEAD absent while GET carries `Content-Length`, or the reverse, fails, and cross-build comparison checks `Content-Length` presence.

## Synthetic evidence output format

Public logs and manifests print only synthetic case/field identifiers, statuses, counts, timings, approved compatibility-list version (`w-to-b-compatibility-list-md@v1`), and SHA-256 digests.
Protected lone-CR identifier side tokens never appear in public output or leak summaries.

Each run writes `manifest.json` holding:

- `mode`, `non_proof_dev_selector`, `base_equals_head_dev_mode`, `w_to_b_compatibility_list`

- `checkout_head`, `incorporated_main`, `build_seconds`, `go_test_timeout`, `issuer_sha256`

- `roles.W`, `roles.B`, `roles.H_or_P`: each with `commit`, `archive_source`, `dispatch_sha256`, `listener_sha256`, `cli_sha256`, and `apihost_harness` (`label`, `source_sha256`, `harness_bytes_sha256`, `executable_path`, `executable_sha256`, `go_version_m_revision`)

- `seeding_builds.pre_first_stage_dispatch` (and `seeding_builds.warning_apihost_seeder` in production mode): separately identified fixture seeders with `label`, `commit`, `archive_source`, `source_sha256`, `harness_bytes_sha256`, `executable_path`, `executable_sha256`, and `go_version_m_revision`

Each leak finding summary prints only `[case=<id> field=<field> surface=<surface> loc=<path> layer=<layer> side=<left|right> sha256=<digest>]`.
