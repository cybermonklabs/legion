# Envoy diagnostic scripts

## e2e-local.sh

Runs the local listener against a throwaway NATS server it builds and runs
itself by default (`internal/testnats/cmd/natsd`), so it needs no container runtime. It
posts signed public GitHub fixtures and a three-paragraph direct message,
checks the one-warning response for a never-seen GitHub repository, reads the
registered session back by id from `/v1/registry/<session_id>` and an id that
never registered as `404 {"error":"no live session <id>; this listener does
not know when it last registered","state":"gone"}` — dispatch://INFRA-392 puts
the state the refusal was decided on beside the kept `no live session <id>`
prefix, with a `last_seen` only when this listener still remembers a
registration, and, when it remembers none, those words in its place rather
than a missing field, so a sender can tell a session this listener watched
reach the gone horizon from one it has never heard of — rejects an unheld
role publish before claiming it for a stand-in session that takes every
delivery from its own NATS consumer, refuses a registration naming a port,
captures the raw notification envelopes, and proves that the shared TypeScript
renderer prints the full direct message once, with no separate summary line
repeating its first line.

```bash
packages/envoy/scripts/e2e-local.sh
```

The run writes its reusable evidence to `packages/envoy/out/e2e/`:

- `envelopes.jsonl` — raw NATS envelope frames
- `session-frames.jsonl` — the envelopes the session took from its own consumer
- `rendered-ts.txt` — `renderInbound` output for every envelope
- `listener.log` — the listener's own log, including one record per send and publish
- `absent-session-response.json` — the 404 body naming the session nothing registered
- `wake-stream.jsonl` — each stored-wake poll, with the stream info, subject
  counts, raw stored-message replies and decoded envelopes, labelled by step
- `wake-http.jsonl` — the stored-wake section requests and their HTTP statuses
  and response bodies
- `wake-metrics-start.txt`, `wake-metrics-unknown.txt` — `/metrics` at the
  start and after the unknown-project wake
- `bus-down-send-response.json`, `bus-down-send-headers.txt`,
  `bus-down-send-result.txt` — the bus-down 503 body, its headers, and its
  status and `time_total`
- `bus-down-client-error.json` — the `EnvoyApiError` the real client raised for it, which says that the message was not sent

## database-skips.sh

The skip reader of the module's database-backed packages: it reads one package's `go test -json` report and fails on any skip in it but those its `EXPECTED_SKIPS` table names.
A database suite skips, which go test counts as a pass and prints nothing for without `-v`, when its variable is unset, and a `t.Skip` left in one skips it with the variable set.
It runs no `go` command.

```bash
packages/envoy/scripts/database-skips.sh --report REPORT.json [-run=PATTERN] [-skip=PATTERN] --package IMPORT_PATH
```

`--report` names the report, and `--package` names its package by the import path the report gives it (`github.com/sjawhar/envoy/<dir>`); both are required, and events of any other package are not read.

It prints `SKIP PACKAGE TEST` for each skip that `EXPECTED_SKIPS` does not name, then `database_skips=N`.
A report that is missing, empty or no test2json stream, one that holds no test of the package that passed or failed (its tests all skipped, or its `TestMain` returned before it ran them), and an `EXPECTED_SKIPS` line the report must hold and does not, print `database_skips=UNKNOWN`, name what could not be read, and exit 1.
A failed test fails the count.
It exits 0 only when tests ran, none skipped but the expected ones and none failed.

## served-openapi.sh

Starts one Dispatch executable on a held loopback port, with a scratch database, and writes the body of its `GET /api/v2/openapi` to a file.
It captures the document that a particular build serves, such as a release; `bun run gen:api` in `packages/contracts` renders the checkout's.

```bash
DATABASE_URL=postgres://ADMIN@HOST/postgres packages/envoy/scripts/served-openapi.sh DISPATCH_BINARY 0|1 OUT_FILE
```

`DATABASE_URL` names a PostgreSQL administrator: the script creates the scratch database and drops it when it ends.
The second argument is `1` to set `DISPATCH_TEST_HOOKS=1`, for a build with the tag `testhooks`, and `0` to leave the hooks off.
It needs `curl`, `psql`, `python3` and `timeout` on the PATH.
It exits 2 on a wrong argument.
It exits 1 when Dispatch does not start, does not answer HTTP 200 with a body or does not stop on SIGTERM, or when the scratch database or directory cannot be removed.

## revocation-check.sh

Runs token, airlock, tenfold and loss scenarios against isolated `cmd/cipherd` processes on a test
Postgres. The `production` mode is client-only; `production-proof` proves that command against
the isolated airlock stack.
Run it from `packages/envoy` on CI or an authorized build machine or Job, never in a shared issue
pod: it builds Go, and tenfold mode offers 2,712.5 validations a second for over two minutes, or
about 3,616.7 with `REVOCATION_CHECK_SCALAR_SECONDS=6` and in loss mode.
In every mode, before it builds the probe, it runs the probe's own unit tests from `packages/envoy`:
`go test -tags testhooks -count=1 ./scripts/testdata/revocation-probe`, which starts no broker and opens no database.
A failure ends the run with exit 1 and a line that names each failed test.

```sh
CIPHER_BINARY="$CIPHER_BINARY" CIPHER_COMMIT="$(git rev-parse HEAD)" \
  CIPHER_BASELINE_BINARY="$CIPHER_BASELINE_BINARY" CIPHER_BASELINE_COMMIT="$BASELINE_SHA" \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" REVOCATION_CHECK_SUMMARY="$TMPDIR/tokens.jsonl" \
  bash scripts/revocation-check.sh tokens
CIPHER_BINARY="$CIPHER_BINARY" CIPHER_COMMIT="$(git rev-parse HEAD)" \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" REVOCATION_CHECK_SUMMARY="$TMPDIR/airlock.jsonl" \
  bash scripts/revocation-check.sh airlock
CIPHER_BINARY="$CIPHER_BINARY" CIPHER_COMMIT="$(git rev-parse HEAD)" \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" REVOCATION_CHECK_SUMMARY="$TMPDIR/tenfold.jsonl" \
  bash scripts/revocation-check.sh tenfold
CIPHER_BINARY="$CIPHER_BINARY" CIPHER_COMMIT="$(git rev-parse HEAD)" REVOCATION_CHECK_TOKENS=200 \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" REVOCATION_CHECK_SUMMARY="$TMPDIR/loss.jsonl" \
  bash scripts/revocation-check.sh loss
```

Loss mode is tenfold's load beside the real `dispatch` and `listener`, which the script builds from this checkout.
In each phase three people lose access: one is taken off a private project, one project turns private, and one person becomes a restricted member.
Both servers must refuse each of their tokens at most 10 s after the loss.

### Inputs

Every input is a variable; the script takes no option and refuses a wrong input (exit 2) before it
creates anything.

| Variable | What it is |
| --- | --- |
| `CIPHER_BINARY` | The candidate `cipherd`: a Go build of `cmd/cipherd` that records its commit (`-ldflags "-X main.buildCommit=<sha>"`, else `vcs.revision`) and was not built from a changed tree. A stub, a build of another command, or a build that records no commit or two different ones, is refused. |
| `CIPHER_COMMIT` | The commit the caller says `CIPHER_BINARY` is. The binary's recorded commit and this checkout's `HEAD` must both be it, and `packages/envoy` must hold no change, since the probe and the candidate's holder are built from this checkout. |
| `CIPHER_BASELINE_BINARY`, `CIPHER_BASELINE_COMMIT` | The baseline `cipherd` and its commit, held to the same rules. Tokens mode and airlock's `baseline` control need them. The baseline may not be `CIPHER_COMMIT`. Tokens mode builds the baseline's holder from that commit, so this checkout's history must hold it. |
| `BROKER_TEST_DATABASE_URL` | A dedicated test Postgres server, `postgres://<user>[:<password>]@<host>:<port>/<database>`, whose login may create and drop databases. It is never passed as an argument (`lib/pg-url.sh`). |
| `REVOCATION_CHECK_SUMMARY` | Where the JSON-lines summary is written: a path that does not exist yet, or an empty file. |
| `REVOCATION_CHECK_CONTROL` | Optional: the negative control to run instead of the check (below). |
| `REVOCATION_CHECK_SCALAR_SECONDS` | Optional, tenfold mode alone: the seconds from one single validation of a token to its next, 8 or 6. The default is 8. Six is how often programs ask, since they use an answer for at most six seconds. |
| `REVOCATION_CHECK_TOKENS` | Optional, loss mode alone: how many tokens the load has. The default is 21,700. With 200 the same check takes minutes. |
| `REVOCATION_CHECK_ENDED_ROWS` | Optional, tenfold mode alone: how many ended pods and Google accounts, half of each, the database holds before the load, from 0 to 200,000. The default is 0. No token comes from one of them, and each read of a token asks for them. The row `tenfold.ended-rows` names how many are stored. |
| `REVOCATION_CHECK_RUN_SECONDS` | Optional: the bound on the probe's run. The defaults are 2400 for tokens, 1500 for airlock, 3600 for tenfold and loss, 900 for production and 1200 for production-proof. |
| `TMPDIR` | Where the work directory is made. |

Candidate command identity comes from this checkout's Go module metadata.
Tokens mode derives the baseline command identity from the baseline commit's metadata and builds its holder with that commit's module files.
Other modes accept a binary-only baseline without its commit in local history only when Go build information names either the old Envoy `cmd/cipherd` or the root module's `packages/envoy/cmd/cipherd`, together with the matching owning module.
An unrelated command or unsupported build metadata is refused even when its commit stamp matches.

It needs `go`, `git`, `jq`, `psql`, `curl` and `python3` 3.9 or later on `PATH`, `tar` in tokens
mode, and `patch` for the `receipt-validity`, `json-jws`, `edge-gate-verify`, `edge-trust-hint`,
`bucket-moves-back`, `shared-bucket`, `undercounted-peak`, `short-steady`, `ends-without-index` and
`watch-16s` controls.

### Production check and isolated proof

From `packages/envoy`, run `bash scripts/revocation-check.sh production` with these required
inputs. An absent input, and a `CIPHER_CHECK_PROXY_URL` that names no port, is refused with exit 2
and its variable name. None has a private default.
Production mode starts no server, opens no database, and never selects a local mode as a fallback.

| Variable | Required value |
| --- | --- |
| `CIPHER_CHECK_API_URL` | The deployed broker's HTTP or HTTPS origin, without credentials or a query. |
| `CIPHER_CHECK_PROXY_URL` | Its HTTP CONNECT proxy origin, `http://<host>:<port>` with the port written out, without credentials. The probe dials the proxy at that address, and adds only its test grant's password in memory. |
| `CIPHER_CHECK_SESSION_DIR` | A dedicated test enrollment's directory containing `key.pem` (PKCS#8 ECDSA PEM) and `enrollment`. Its live-grant list must be empty. Use no live worker's enrollment. |
| `CIPHER_CHECK_SECRET` | An automatically permitted GitHub-read profile behind the airlock. |
| `CIPHER_MONITORING_PROJECT` | The actual deployed project's id. |
| `CIPHER_MONITORING_FILTER` | The actual deployment's resource selectors in Cloud Monitoring filter syntax. The probe adds each metric's type. |

`REVOCATION_CHECK_SUMMARY` and `TMPDIR` are also required. `REVOCATION_CHECK_RUN_SECONDS` defaults
to 900. This mode needs `go` and `timeout`, not a broker binary or a Postgres login.
`CIPHER_CHECK_TARGET` optionally supplies a whitespace-separated GitHub account or repositories
to narrow a profile that requires a target, using the same grammar as the client's `--target`.
The read is `GET https://api.github.com/rate_limit` by default. `CIPHER_CHECK_GITHUB_HOST` and
`CIPHER_CHECK_GITHUB_PATH` can name an authorized GitHub-read destination, including the isolated
proof's stand-in. The release supplies the proxy's trusted root certificates.

Before merge, prove the production command in an isolated build Job:

```sh
CIPHER_BINARY="$CIPHER_BINARY" CIPHER_COMMIT="$(git rev-parse HEAD)" \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  REVOCATION_CHECK_SUMMARY="$TMPDIR/production-proof.jsonl" \
  bash scripts/revocation-check.sh production-proof
```

The isolated proof must exit 0. With `REVOCATION_CHECK_CONTROL=baseline` and the baseline binary
inputs, it must exit 1: the removal-header check and deployed metric observations cannot pass.
The airlock `header-shim` run must also fail its header-versus-gauge and unknown-placeholder
checks before using the production command.

### Negative controls

`REVOCATION_CHECK_CONTROL` selects one. A control run must exit 1 with the rows named here failing.
A failed probe test, or a build, setup or transport failure (`<mode>.probe-tests`, `<mode>.stack`,
`<mode>.setup`), is not the negative witness.

| Mode | `REVOCATION_CHECK_CONTROL` | What changes | Rows that must fail |
| --- | --- | --- | --- |
| tokens, tenfold | `receipt-validity` | The probe is built with `testdata/revocation-probe/controls/receipt-validity.patch`, applied to `internal/ciphertoken` through `go build -overlay`, and with `-X main.renewerValidity=receipt`. The probe's `ciphertoken.Verifier` and its batch renewer then count validity from the answer's arrival. | tokens: `tokens.validity.delay-3s`, `tokens.validity.delay-4.9s`, `tokens.validity.exhausted`. tenfold: `tenfold.*.revocation.scalar`, `tenfold.*.revocation.batch`. |
| tokens | `json-jws` | The candidate's broker, and the `cipherd` the probe runs `issuer-keys` with, are built from this checkout with `controls/json-jws.patch`, applied to `internal/cipher/jws` through `go build -overlay`. They take `CIPHER_BINARY`'s place, and the identity row names them `<CIPHER_COMMIT> with controls/json-jws.patch`. The shared compact parser that `jws.Parse` and `jws.Verify` both call then parses with `jose.ParseSigned`, which takes either JSON serialization, in place of `jose.ParseSignedCompact`. The baseline broker and both holders are unchanged. | `tokens.proof.json-refused`, while `tokens.proof.compact-accepted` still passes. |
| tokens | `edge-gate-verify` | The candidate's broker, and the `cipherd` the probe runs `issuer-keys` with, are built as for `json-jws`, with `controls/edge-gate-verify.patch` applied to `internal/cipher/record`. `record.ClaimedLoginHint` then reads the hint through `verifiedRequest`, so the edge's gate verifies the signature before it refuses: a Workspace request with a corrupted signature passes the gate, spends the address's bucket and is refused `REQUEST_INVALID` by the handler. | `tokens.edge.workspace-corrupt`. `tokens.edge.workspace-valid` fails with it, since the corrupted requests spent the bucket its burst needs. |
| tokens | `edge-trust-hint` | The same, with `controls/edge-trust-hint.patch` applied to `internal/cipher/api`. The device handler then opens a device authorization for every request whose login hint the compact parse reads (`record.ClaimedLoginHint`), without calling `Deps.DeviceLogin`, which verifies the request object: a forged outside-Workspace request answers 200 and writes a row to `oauth_device_codes`. | `tokens.edge.outside-forged`. `tokens.edge.outside-valid` fails with it, since its login then writes no `credential_requests` row. Rows that approve a machine login opened under this build can fail too. |
| tokens | `bucket-moves-back` | The candidate's broker, and the `cipherd` the probe runs `issuer-keys` with, are built as for `json-jws`, with `controls/bucket-moves-back.patch` applied to `internal/ratelimit`. A take or a change of rate stamped before a bucket's last update then moves that update back to its own stamp, so the next take refills the time between the two a second time, and concurrent senders from one address can be answered 200 faster than the bucket's 2,800 a second. | `tokens.bucket.bounded`. |
| airlock | `baseline` | `CIPHER_BASELINE_BINARY` runs in the candidate's place. | One or more of `airlock.mint.*`, `airlock.evict.*` and `airlock.etag.grant-isolation`. |
| airlock | `header-shim` | The probe adds `Cipher-Proxy-Values-Removed` to every 407 that has none, and deletes nothing. | `airlock.evict.http1` and `airlock.evict.http2`: the call after the eviction then carries a removal header that the `broker_airlock_value_entries` gauge did not fall by. `airlock.evict.unknown-placeholder`: its 407 then carries a removal header, where the row requires none (`airlock.go`, `unknownPlaceholderRow`). |
| airlock | `watch-16s` | The candidate's broker is built from this checkout with `controls/watch-16s.patch`, applied to `internal/cipher/proxy` through `go build -overlay`, so its watch reads each carried grant every 16 s. The probe phases on that interval the same way, so the read after the revocation begins more than 10 s after its send. | `airlock.ws.revoked-closes`. |
| tenfold | `shared-bucket` | Both brokers are built from this checkout with `controls/shared-bucket.patch`, so token reads spend the shared 50/s account bucket. | `tenfold.*.scalar.completed` and `tenfold.*.no-capacity-429`. |
| tenfold | `ends-without-index` | Both brokers are built from this checkout with `controls/ends-without-index.patch`, applied to `internal/cipher/store/serviceends`, so each question whether a token's pod has ended goes through all ended pods. It needs `REVOCATION_CHECK_ENDED_ROWS`, and the check that it goes with has to pass with the same number. Use 200,000 rows: one question then takes a processor tens of milliseconds, and the load asks over 2,700 a second. With 2,000 rows it takes under a millisecond, and the control can pass. | `tenfold.*.scalar.completed`. |
| tenfold | `undercounted-peak` | The probe is built with `controls/undercounted-peak.patch`, applied to `internal/ciphertoken` through `go build -overlay`. Each verifier's `LivePeak` then counts half the tokens it holds live at once, which is below the probe's floor. | `tenfold.capacity`. |
| tenfold | `short-steady` | The probe is built with `controls/short-steady.patch`, applied to its own `tenfold.go` through `go build -overlay`. Each steady phase is then scheduled for 56 s, not 64. The offered, completed and renewals rows count against figures from the same constant, so they need not fail. | `tenfold.report`. |
| tenfold | `introspect-503`, `introspect-timeout` | After the warm-up, the probe answers every hundredth unaffected introspection with 503, or holds it past its deadline. The offered schedule is kept. | `tenfold.*.scalar.completed`. |
