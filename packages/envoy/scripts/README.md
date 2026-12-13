# Envoy diagnostic scripts

## audit-check.sh

Builds the maintenance and advisory-registry runtime inputs once, then runs the real-process
driver against the head and each declared causal control.
Its modes are `build`, `maintenance`, `locks` and `schema`.

```bash
bash packages/envoy/scripts/audit-check.sh build \
  --source-root "$PWD" --head "$(git rev-parse HEAD)" --out "$TMPDIR/audit-build"
bash packages/envoy/scripts/audit-check.sh maintenance \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/maintenance" \
  --previous-broker "$TMPDIR/audit-build/previous/broker"
```

Run from a checkout that holds `BASELINE_SHA` and set `BROKER_TEST_DATABASE_URL` to PostgreSQL 18.
`DEV_BROKER_POSTGRES_URL`, when set, supplies that test URL instead.
All path arguments are absolute.
The full build, cross-release rows, two-command proof, long build and control runs belong in
the one `broker-multiprocess` CI job, not an issue pod.
The job runs `maintenance`, `locks` and `schema` under its 60-minute job and 45-minute tagged-test guards.
A pull request runs graph-reached work admitted by `.github/ci/pull-request-held-back.json`; labels do not override placement.
Merge groups, scheduled runs and ordinary dispatches request the full eligible configured population.
The `broker-multiprocess` unit is held back on pull requests; it still runs in merge groups.
`build --broker-only` builds the broker and agent-secrets without a driver or controls.

`maintenance` proves preserved migration history and bigint/timestamp order, a serving boot
that builds pending `0061`/`0062` under `8330002`, rechecks their recorded state under that key,
and leaves a pending timestamped concurrent-index file unexecuted and unrecorded, a failed or interrupted
build left unrecorded, a real concurrent build active beyond 300 seconds while the previous
serving broker serves within its unchanged startup bound, interruption/INVALID-index repair,
real grant-log work-pool saturation and connection hooks, work redial after a
password-authenticated role's token changes (the first token refused with 28P01 on the work
pool's route, each of two held new work backends minting and signing in with the changed one),
two explicit runners with idle context-aware retries, and uncertain-unlock backend disposal.
The closed-set boot holds a database writer on each of `0061` and `0062`, as the explicit-runner
hold does, and observes each build after its `pg_stat_progress_create_index` row appears.
Its `pg_locks`/`pg_stat_activity` monitor samples every 20 ms through the first sample after
health 200; a gap above 100 ms or no active build sample makes `closed-set-boot-lock` UNKNOWN.
During each build or cleanup the backend must hold granted `8330002` and no granted `8330001`.
`closed-set-boot-release` checks every boot backend after the last version record's 100 ms grace,
and the first post-health sample without that grace, then captures every statement of another
boot on the fully recorded database and requires no try of `8330002`.
The separate `closed-set-recheck` run starts a head boot after explicit migrate's held `0061`
build has a progress row.
The boot's statement record must show a refused try during the hold, no `0061` build, cleanup or
version statement while the key is held, and none after explicit migrate records `0061`.
Explicit migrate's record must precede its unlock.
`closed-set-builder-exclusion` runs both start orders against the predecessor.
Each first builder's `0061` build is held database-side; the second starts after its progress row.
Both builders' complete statement records, not samples or final index state, decide exclusion.
In the boot-first order, `closed-set-idle-retry` requires a refused explicit try, no sampled
ungranted `8330002`, no open statement or transaction between tries, no cleanup of the
in-progress INVALID index and no `0061` build after the boot's record.
It records that `0061` indexes `oauth_access_tokens` and that the old build permits the explicit
transactional prefix to reach its mixed-key acquisition; either missing fact makes it UNKNOWN.
The statement records reuse `ciphertest/pgrelay`, including prepared and short statements and
the PostgreSQL result of each try, without recording Bind parameter values.
`runner-lock-order` samples both Runner B starts of the two-runner scenario and requires no
granted or waiting `8330002` while B retries the migration-runner class.
Runner A's held build is the timestamped fixture, not a closed-set file.
Separate controls remove each builder's mixed-key hold, bypass recheck, retain the boot's key,
block on the mixed key, retain it during the long unrelated build, or take it before the runner
class; only the corresponding sampled or statement-recorded cause catches each control.
During the long timestamped build, the predecessor's boot serves within its 300-second bound while
explicit `migrate` holds `8330002` only around the closed-set files
(`old-boot-progress-unrelated-build`).
The predecessor is the `BASELINE_SHA` broker the release builder makes; its own `0061`/`0062` must
match head's byte for byte, and its build stamp must name that commit.
The previous serving broker starts once the builder's `pg_stat_progress_create_index` row shows
the scan phase; one 300-second bound covers its health 200 and an authenticated route, with the
route's login and enrollment.
Each of those requests runs under that bound, and a failed request is a recorded status or
failure kind, so the scenario still reaches its final index, version, process and SQLSTATE checks.
`old-boot-lock-observations` samples `pg_locks` and `pg_stat_activity` every 20 ms from the
builder's start until the concurrent statement ends, at its version record or by an end of its
own a sample sees (an error, a deadlock among them, or the builder's backend gone), which the
evidence records as `statement_end`: a gap above 100 ms, a failed sample query or a monitor that
stopped while the statement still ran is UNKNOWN.
While the concurrent statement runs, a sample with the builder's granted key `8330001` or the old
boot waiting on it fails, as do a change of `pg_stat_database.deadlocks`, a reported `40P01`, and
a `55P03` other than a retried version-table step that later succeeds.
A gap, a failed sample query or no sample of the concurrent statement makes both race properties
UNKNOWN, even beside such a failure, so that run never catches a control.
The disposal target is a compiled test executable of the actual command source.
It holds the command's existing result writer before deferred `Store.Close`, so outer cleanup
cannot hide a backend incorrectly returned to a pool.
The capture relay selects that backend's client statement by the advisory registry's
migration-runner unlock expression, before forwarding its Parse or Query frame.
It suppresses only the unlock's result rows, not an ordinal response after a counted commit.
Membership checks pass unchanged, and CommandComplete, ReadyForQuery and both sockets remain
intact so that only the command's uncertain-unlock cleanup can dispose of the backend.
The disposal property also drops the answer to `8330002`'s unlock after `0061` and requires the reported error, the closed backend, and no `0062` statement or `DISCARD ALL` after it.
Runner A of the two-command proof is the same kind of target, compiled from the probe source.
Its writer holds it after it reports every migration applied, which it does only after
PostgreSQL acknowledged its unlock, so the proof reads A's builder backend still alive without
the runner class before the connection closes.
Every mutant gets its own compiled target from its retained source, never the head driver's Store.
The previous serving broker is the one production runs during the roll: `build` extracts it from
the image `testdata/audit-previous-broker-image` pins, records the image and digest in
`previous/manifest.json`, and the scenario takes it as `--previous-broker`.
Without it, `old-boot-during-index` and `old-boot-lock-observations` are UNKNOWN, never a pass.

`locks` drives each release's actual flow for every deployed advisory class and proves `TryHold` is nonblocking on real PostgreSQL.
The `mixed-migration` row runs the merge-base release's serving boot and the head's explicit
`migrate` on pending closed numbered concurrent files.
It observes repeated idle tries with no open transaction, snapshot or advisory waiter, rather than
requiring a blocked `pg_locks` waiter.
Explicit migrate holds the canonical `MigrationRunner()` class for its whole run and takes
`MixedMigration()` (`8330002`) second only across each shared `0061`/`0062` check, build and record.
Serving boot builds those two under `MixedMigration()` when still pending; both runners leave
timestamped concurrent builds to `envoy-broker migrate`.
The explicit runner acknowledges the compatibility unlock before unrelated index or initialization
work, so a merge-base boot can progress while that later work runs.
The storetest-template row runs that release's real bootstrap on `postgres` under a fresh login.
The onepassword-budget row runs each release's own `onepassword.NewBudget` spend over that release's real store, in a test executable.
`schema` runs the merge-base broker's health, enrollment, request and renewal on the head schema.
Both use the one `internal/testbaseline.Commit`/`releases_multiprocess_test.go` builder.
CI selects `BASELINE_SHA` through `.github/scripts/edited-migrations-base.sh`.
A dispatch on main must supply `migration-base`; without it, selection fails rather than comparing HEAD with itself.
This lock/schema identity is separate from the shared audit harness's pinned previous-serving
image, whose exact digest remains in `testdata/audit-previous-broker-image`.

The build records each binary's digest, flags and actual source root.
The generic runner passes head `.broker.source_root` or the control's `.binary.source_root`
as `AUDIT_SOURCE_ROOT`; controls read their own retained source, not the driver's checkout.
Local callers without supplied binaries share one fallback build until `cmdtest.Main` ends.
Children inherit `AUDIT_BINARIES`, so generic fixtures reuse the supplied broker instead of building an unused head.
Copied probe modules omit only `internal/cipher/proxyrules/lean/.lake`, as the control build does,
and keep each symbolic link as a link.
Head runs every required property of its mode.
A control runs the same driver for its literal `must_fail` and `must_pass` properties, so an
unrelated control does not repeat the 305-second observation.
Each required named test must emit its own terminal event and every required property must
have evidence; missing input, a skip or a package-only pass is unjudged.
The CI parent check reads `cipherd_test`'s result and cache provenance from
`bazel-test/broker-multiprocess-broker-multiprocess-1/test-results.jsonl`.
It joins each row marked `executed` to
`go-test-events/bazel/broker-multiprocess-broker-multiprocess-1/executed.jsonl` by the complete BEP id.
Each executed result must map to exactly one existing, nonempty event file.
The join keeps configuration, run, shard and attempt distinct, so another result's passing events or top-level log cannot replace missing evidence.
A cache-only result supplies no execution events for the parent check.
It requires `TestAuditRuntimeMaintenancePrerequisite`,
`TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass` and
`TestTheMergeBaseBrokerServesOnTheHeadSchema` each to pass in
`github.com/sjawhar/envoy/cmd/cipherd`.
The target inherits the existing `external` tag through `test_tags`, so a cached pass cannot replace those execution events.
An unrelated failure or an unfinished scenario cannot count as a caught control.
The uploaded evidence contains identities, counts, statuses and non-Output test2json events,
not raw process logs, requests or credentials.
The one Output line kept is the work-pool redial test's structured observation, and only its
allowlisted fields: backend process ids, the SQLSTATE that refused the first token, and each new
backend's fresh mints and sign-in method.
A passing redial row without that line is UNKNOWN.
Before each step that can end the maintenance test with `t.Fatal`, its driver records a progress row of the stage it reached: no property, case `progress` and status `PASS`.
The stage is one of the fixed names of `auditStages` (`cmd/cipherd/audit_runtime_maintenance_test.go`), and beside it the row keeps only numbers and booleans, such as the disposal target's backend process id, the bytes the relay dropped and the target's exit status.
A progress row judges no property, so it never catches a control.
A child run whose native verdict is fail or unknown also leaves `failure.json` beside `run.json`, which `run_child` reads from the full test2json stream and the progress rows before it deletes the private capture.
Its fields are `first_failed_test`, the test of the stream's first `fail` event; `source_site`, the `file.go:LINE` that starts that test's first `Error` or `Fatal` line; `stage`, the stage of the last progress row; and `exit`, `converter_exit` and `filter_exit`, as `run.json` holds them.
Each of the first three is null unless it has its one safe shape: a test name whose parts hold only letters, digits, `_`, `.`, `#` and `-`; a site that matches `^[A-Za-z0-9_./-]+\.go:[0-9]+$`; or a stage on `failure_record`'s list, which is `auditStages`.
So no Output text, stderr, environment, DSN or credential enters the file.
A fatal of the parent test ends it at once, so `stage` names the step that fatal ended; a subtest's failure does not end the parent, so a later stage can follow it.
When jq cannot read the stream or the progress rows, those three fields are null and `filter_exit` holds jq's exit status, unless the event filter had already failed.
A passing run removes any `failure.json` an earlier run left, and the file changes no verdict.

Exit codes: 0 means all required observations passed and causal controls were caught;
1 means failure; 2 means usage; 3 means unjudged work.
`audit-check.test.sh` tests the shared parsers against the original real test2json captures
without a broker, database or build.
It also runs `run_child` against stand-in drivers and a stand-in `go tool test2json` that passes their events through: a failed test whose output and stderr hold a DSN, a token and a path, a crash, a pass, and streams whose test name, site or stage has no safe shape or that jq cannot read.

## pending-cap-check.sh

Builds immutable stack and mutant binaries, drives the broker and Dispatch as real processes, and saves redacted paging, statement-plan, reader-identity and production evidence.
It needs Bash 5.1, jq, Bun, curl, psql, python3, git, GNU coreutils (`dd` with `iflag=skip_bytes`, `stat` and `sha256sum`); `build` also needs Go, tar and patch.
Run `build`, `capture`, `run` and `controls` outside an issue pod.
The runtime commands use `dev-stack.sh --binaries`, its disposable databases, its dev issuer and its Dispatch dev sign-in.
Live deployment reads need `gh` for the apply record and pin, `kubectl` for the rollout, and `gcloud` for the complete production log window.
Registry capture needs the Docker CLI with buildx, externally when unavailable locally; it runs only `imagetools inspect`, with no daemon, container execution or pin write.

```bash
bash packages/envoy/scripts/pending-cap-check.sh build --source-root "$PWD" --out "$TMPDIR/pending-cap-bin"
bash packages/envoy/scripts/pending-cap-check.sh capture \
  --binaries "$TMPDIR/pending-cap-bin" --evidence "$TMPDIR/pending-cap-capture"
bash packages/envoy/scripts/pending-cap-check.sh run \
  --binaries "$TMPDIR/pending-cap-bin" --evidence "$TMPDIR/pending-cap-evidence"
bash packages/envoy/scripts/pending-cap-check.sh controls \
  --binaries "$TMPDIR/pending-cap-bin" --evidence "$TMPDIR/pending-cap-controls"
bash packages/envoy/scripts/pending-cap-check.sh proof-control \
  --binaries "$TMPDIR/pending-cap-bin" --evidence "$TMPDIR/pending-cap-controls"
```

Set `LEGION_TEST_PG_DSN` or `BROKER_TEST_DATABASE_URL` to a PostgreSQL 18 superuser on a literal loopback address with explicit `sslmode=disable` that may create databases.
The broker wrapper starts the explicitly compiled test-binary adapter (`pending-cap-driver`, built with `go test -c` from `scripts/testdata/pending-cap-driver`) which runs `broker migrate`, owns the opt-in `pgrelay` wire-capture ledger and a transparent loopback HTTP forwarder, and starts the supplied unmodified head or mutant broker executable.
`dev-stack.sh` runs `broker migrate` before it serves, with only `PATH` and the database URL; the wrapper runs the supplied broker's own `migrate` for that call and starts the adapter only for the serving broker.
The wrapper also appends the seed launcher's service login and its worker-pod binding, which `requestseed` needs; `--audience` selects this stack's pod audience without changing the browser suite's default.
Evidence hashes the actual broker executable, the capture adapter binary, and the capture source files separately.
No server-wide or template-database setting changes, and no auto_explain log parsing is used for Page accounting.

`run` checks 0, 1, 99, 100, 101 and 251 records, equal-timestamp ties, another approver, 151 newer hidden private-project candidates (short/empty nonterminal pages and unmarked 409 with `<=100` visible), build-generation isolation/fault/activation (`G1`/`G2`/`G3`), and mixed pending/expired rows.
`run` and `capture` each seed the same 1,000,000 historical grants over 10,000 history enrollments as `storetest.SeedBulkHistory`, once per disposable broker database, before checking n0.
Both callers use `internal/cipher/store/storetest/bulk_history.sql`; there is no reduced runtime corpus.
All trigger-bypassed immutable fixture writes (the history load, another-approver updates, and timestamp-tie updates) quiesce and wait for the exact owned broker child, derive and reconcile membership offline via `storetest.BulkFixture` and `MigrateAll`, and then resume the broker.
The harness creates one real signed request for the measured viewer, withdraws it through `requestseed`'s pod client, and verifies that it is cancelled before loading history.
That request's enrollment and approver explicitly select the history template; another approver's earlier seed cannot select the viewer.
The template enrollment's disposable lease is extended to a day, matching its 9,999 history copies, so the load cannot cause its lapse sweep to change the grant distribution.
The cancelled template is naturally absent from pending/expired membership, not removed from expected lists by its id.
`history-corpus-start.json` and `history-corpus-end.json` report actual history grants, history enrollments, additional stack enrollments and the additional enrollments still live separately.
Setup and completion fail unless the history has exactly 100 grants per enrollment, 100,000 granted records for the measured viewer, 900,000 for the other history viewer, and the original lifetime, expired/revoked and per-row distributions.
Additional live stack enrollments, including the signed boundary requests, do not count toward the history's 10,000.

`run` compares ordered record ids, all v2 pagination metadata, the actual judge helper and both documented procedures, the approval page's 100 forms and exact 151 unshown, and the shared relay predicate.
Each route call is delimited in-band through the opt-in `pgrelay` capture relay with sealed, frame-associated nonce queries, and replayed immediately on a direct read-only `REPEATABLE READ` snapshot (recorded explicitly as a replay snapshot, not the original HTTP snapshot) after gating on exact semantic result and parameter-byte equivalence.
Measurements reuse `internal/explaintest`'s `ExplainEnvelopeIn` across `force_custom_plan`, `force_generic_plan`, and warmed `auto` (`5` warmups), retaining full `Envelope` JSON (including load `SERIALIZE TEXT`/`BINARY` and observed `pg_prepared_statements` `GenericPlans`/`CustomPlans` counters).
Each pending page transaction must execute one selection (`S<457`), at most 101 distinct selected candidates (`C<=101`, including hidden and lookahead), at most one set-oriented payload load (`H<=44*C`, zero loads at `C=0`), and total shared blocks `T<=4900`, with no unbounded complete/count read.
Valid structural or budget violations record `FAIL`; incomplete, malformed, tampered, or replay-mismatched page, forbidden-read, or membership evidence records `UNKNOWN` and never catches a control.
Background operations intersecting either nonce boundary remain in the capture, including their errors and ledger issues.
Outside page transactions, only complete, side-effect-free reads can be replayed; background writes, row locks and side-effect functions remain recorded by id without being executed on the replay connection.
Replay errors append `UNKNOWN` without discarding an earlier structural `FAIL`.
`G1` confirms own generation `1` remains ready beside an unready later generation `2` with its own relation and `pending_membership_version()`.
`G2` removes generation `1`'s committed ready marker (`ready=false`, `completed_at` null, on the same row, so its `tracking_active` stays and source writes keep passing the membership guard) and requires `503 PENDING_GENERATION_NOT_READY` with `Retry-After: 60`, one broker `WARNING` log line and one metric increment naming generation `1` per call, exact same-call byte-for-byte Dispatch v1 relay equality (including `answer_id` and `Retry-After`), and declared v2 `503` (never `502` or partial `200`).
`G3` commits readiness again on that row, as the explicit runner does, in the same running broker process (verified by unchanged PID) and requires the next call to immediately use the bounded page with no restart and no unbounded read.
An unmarked read over 100 candidates (including hidden candidates) must answer `409 PENDING_PAGING_REQUIRED`.
`capture` shares this driver and then boots a brokerless Dispatch wrapper, which unsets only the two broker-client settings, to capture v1's `null`.
Request tokens, cookies and raw process logs stay in the run's temporary directory; only a stack that never became ready leaves a sanitized copy of its startup output, below.
HTTP response evidence retains a SHA-256 of the exact bytes and a record_id-only pending/items shape with continuation bytes redacted.
The same-call v1 comparison uses raw bytes only in memory, retaining hashes and refusal bodies for its result.
Capture retains exact owned-fixture SQL, bindings and database results for replay; authentication frames and BackendKeyData secrets are excluded.
Evidence keeps record ids, counts, capture/replay reports, binary identities and predicate-redacted request lines as steps finish.
Each scenario and positive-control run resets its own properties, replay manifest and startup record before boot; reusing its evidence directory cannot reuse an earlier verdict.
The tie fixture fails unless all intended boundary rows share their timestamp, and its signed requests must still traverse completely.

Each patch declares its scenario and causal assertions.
A mutant is caught only after the stack booted, the corpus seeded and the scenario completed, with every declared failing assertion observed to fail and every declared passing assertion observed to pass.
Boot, seed, capture, or replay failure is `UNKNOWN`, never a catch.
Declared broker and Dispatch mutants cover `second-selection-batch`, `per-candidate-loading`, `short-page-dropped-continuation`, `newest-marker-keying`, `unready-legacy-fallback`, `readiness-cached-at-start` (initialized unready before `api.Register`), `undeclared-generation-503`, `default-101` (exercised at the 101 boundary), `legacy-truncate` (`must pass: unmarked-statements`), `honor-1000`, `cap-complete-method`, `count-before-refuse`, `skip-second-continuation`, and all four Dispatch telemetry controls (`no-fields`, `rows-one-short`, `continuation-left`, `single-unmarked-request`).
A stack that never prints `dev-stack: ready.` leaves `stack-startup.json` in that run's evidence directory before its temporary directory is removed.
It records whether dev-stack exited by itself (`exited`) or was stopped by SIGTERM after 180 s without readiness (`readiness-timeout`), the exit status `wait` observed for that one child, and the elapsed seconds.
Its `output` is dev-stack's own output from before readiness, which includes the log of a process that exited during startup; no state, token or log file of the stack is copied.
Each export, Authorization, cookie, bearer or credential-named setting line is replaced by a marker, and JWTs, URL user information, hex runs of 32 or more characters and runs of 24 or more that mix upper case, lower case and digits are redacted; `removed_lines` and `redacted_values` count both.
The harness prints the same reason and the last 40 sanitized lines.
Every mutant identity and declaration in `manifest.json`, including preconditions, must match the patch files in `testdata/pending-cap-mutants/` before any control stack boots.
Every control scenario that runs statement assertions also loads the full shared history once; approval-only controls need no additional history load.
Every mutant is compiled during `build`, not merely checked for patch application, with its retained build log printed on failure.
The healthy positive controls require a scopeless token's 403 to remain pending and a dismiss POST to be skipped.
`controls` and `proof-control --binaries DIR` also execute the adapter's fixed-C adjacent measurement controls (`S=456` passes/`S=457` fails, `H=44*C` passes/`H=44*C+1` fails), with one combined positive case, through the exact same `budget` predicate used for actual explicit and unmarked calls.
`proof-control` checks the predicate's committed captured cases and replays any control lines saved under its evidence directory.
`readers --inventory-source packages/envoy/internal/textcheck/pending_readers_test.go --required-commit SHA --evidence DIR` expands the single reader inventory into one evidence row per member.
Supply the compatible-reader expansion's actual merge commit on main, not the stacked branch SHA (the merge queue squashes) and not the cap checkout's HEAD.
`PENDING_READER_COMMIT` is an alternative to `--required-commit`; omitting both or giving no full SHA is usage, before any network read.
`reader-source.json` retains that explicit source receipt, and every member records whether it exists at that source.
Operator procedures retain their inventory reason, released source and actual traversal test instead of being called non-readers.
`production --merge SHA --infra-merge SHA --evidence DIR` checks serving identities, the pinned broker rollout and the complete post-apply log window.
Both require the deployment inputs listed by `--help`; no private deployment name is a default.
`PENDING_APPLY_RECORD_PATH` is the deploy repository's apply-record reader, and `PENDING_INFRA_MERGE` selects an optional apply read for `readers`.
Capture the pinned image externally, then bring the directory back unchanged:

```bash
bash packages/envoy/scripts/pending-cap-check.sh registry-capture \
  --image "$PINNED_BROKER_IMAGE" --evidence "$TMPDIR/pending-registry"
bash packages/envoy/scripts/pending-cap-check.sh readers \
  --inventory-source "$PWD/packages/envoy/internal/textcheck/pending_readers_test.go" \
  --required-commit "$COMPATIBLE_READER_MERGE_ON_MAIN" \
  --registry-evidence "$TMPDIR/pending-registry" --evidence "$TMPDIR/pending-readers"
bash packages/envoy/scripts/pending-cap-check.sh production \
  --merge "$CAP_MERGE_ON_MAIN" --infra-merge "$BROKER_PIN_MERGE_ON_MAIN" \
  --registry-evidence "$TMPDIR/pending-registry" --evidence "$TMPDIR/pending-production"
```

The receipt binds the exact image and digest to the raw manifest's sha256, capture time and the labels of every real platform; only `unknown/unknown` attestations are skipped.
Every platform must name this repository's canonical public source and the same full revision.
Only the pin digest and real platform descriptor digests qualify as serving images, never attestation digests.
Without a receipt, a live caller with Docker can capture the same documents; with no Docker and no receipt, identity stays pending.
Production additionally requires the Dispatch log namespace and container so the window cannot mix another deployment's traffic.
It records the fleet observation at the health read, verifies rollout, then closes the interval at a later read time.
Preserve the same production evidence directory across looks to reuse its first observed compatible fleet timestamp; no earlier timestamp is inferred.
Old or unproved serving builds and empty or refused-only traffic remain pending; a proved reverted rollout or a selected 409 or bad 200 fails.
`--from-captured DIR` reads `health.json`, `apply-record.txt`, `pin.txt`, `deployment.json` and a complete `pods.json`; registry documents come from `--registry-evidence` or `DIR/registry`.
Production also reads `window.json` (`read_at`, `fleet_observed_at`) and `dispatch-lines.jsonl`.
`observations.jsonl` records the exact argv, start and end times and exit status of each external or captured-document read; the registry's original capture time remains in its retained receipt.
`pending-cap-check.test.sh` exercises these parsers and verdict precedence without a real stack; a stand-in dev-stack that exits, or stays unready, checks the retained startup evidence.
Exit 0 means pass, 1 a failure, 2 usage and 3 pending or unread; failure takes precedence over pending.
The relay predicate proves traversal only for a configured broker: brokerless v1's valid `200 null` has zero pages and is not a qualifying production traversal.

## hot-reads-check.sh

Runs the retained actual-process drivers and validates captured production observations.
It does not build, install or fetch missing inputs.
Bash and Python 3.11 or later are required.
The standalone `hot-reads-check.test.sh` uses synthetic exports and child executables to test the interface and refusals, without a database, broker, Go build or network.
Those synthetic cases prove neither a production observation nor a process driver's broker behavior.
Its Bazel target, `//packages/envoy/scripts:hot_reads_check_test`, holds `cmd/cipherd/README.md` beside the scripts so that the copied runfiles tree has `packages/envoy/cmd/cipherd`, the directory the wrapper runs each driver from; without it every head and control run is UNKNOWN with `executable unavailable or did not finish`.
Under Bazel the test keeps each case's `report.json` files and an `invocation.json` (case, command, exit and expected exit) in `hot-reads-check/case-N/` of its undeclared outputs, never the capture tree, environment or raw child output.

```bash
bash packages/envoy/scripts/hot-reads-check.sh pending \
  --baseline "$BASELINE_SHA" --capture-dir "$OUT/pending" \
  --binaries "$BIN_DIR" --mutants-dir "$MUTANT_BIN_DIR"
bash packages/envoy/scripts/hot-reads-check.sh page-accounting \
  --baseline "$BASELINE_SHA" --capture-dir "$OUT/page-accounting" \
  --binaries "$BIN_DIR" --mutants-dir "$MUTANT_BIN_DIR"
bash packages/envoy/scripts/hot-reads-check.sh index-readiness \
  --capture-dir "$READINESS_EXPORTS"
bash packages/envoy/scripts/hot-reads-check.sh production \
  --capture-dir "$PRODUCTION_EXPORTS" --merge "$MERGE_SHA"
```

All path arguments are absolute.
Every mode requires `--capture-dir`; production also requires a 40-hex `--merge`.
The other options are `--baseline`, `--binaries`, `--mutants-dir` and `--deployment-input`.
`--help` and `-h` print the interface.
The report is `CAPTURE_DIR/report.json`, including command/options, source and executable identities, assertions, controls and final verdict.
Usage errors also print JSON; without a valid capture path they cannot write a report file.
Exit 0 means every required assertion and control passed, 1 means a measured failure, 2 means usage error, and 3 means UNKNOWN or incomplete evidence.
Missing evidence takes precedence over a measured failure, and a skip or smoke-only run never passes.

### Retained process inputs

Run process modes on an external disposable proof worker, not an issue pod.
`pending`, `skew`, `held`, `page-accounting` and `membership-migrate` invoke their named `TestCipherd…Process` drivers with `ACTION=run`.
The wrapper sets each driver's exact prefixed `SOURCE_ROOT`, `INPUTS`, `CAPTURE` and `LABEL` variables.
Head must finish with passing native and structured evidence before the wrapper starts any control executable.
A failed or incomplete head ends that mode, retaining its FAIL or UNKNOWN verdict.
Each control must retain its driver's `control=CAUGHT` summary, not just a nonzero exit.
The first uncaught or incomplete control ends the remaining control sequence for that mode.
Completed evidence is retained; missing or unrun controls remain unproven, never passed.
A passing head followed by caught controls still runs the full declared inventory.
The wrapper requires both the native named terminal test event and the driver's single final `evidence.jsonl` summary.
It records `test-exit-code` for the held controls' passing-head checks.
Raw test output stays in private temporary storage; only safe structured driver records and native terminal events enter the report.

For head, `--binaries` names either the retained input directory, its parent containing `head`, or a collection containing `MODE/head`.
For controls, `--mutants-dir` contains `LABEL` directories, optionally under `MODE`.
Skew uses the pending build's inputs.
Each retained input directory holds `manifest.json` and `bin/driver`, plus every executable its existing driver requires.
The pending, page-accounting and membership builders already retain `bin/driver`.
For held, retain the exact external test executable used for the build at `bin/driver` as well.
The wrapper checks retained executable digests; the actual drivers check source, overlay and baseline identity again.
No supplied executable has a build fallback.

`--baseline` sets `BASELINE_SHA`.
Otherwise the retained manifest's baseline, then the explicitly supplied `BASELINE_SHA`, is used.
`--deployment-input` passes the existing producer adapter to membership as `MEMBERSHIP_DEPLOYMENT_INPUT`.
Page accounting passes `PAGE_ACCOUNTING_SCALE` (default `full`) and the explicitly supplied `PAGE_ACCOUNTING_MEMBERSHIP_MIGRATE_REF`.
A smoke run remains UNKNOWN.
The full M3 run requires that reference to same-head M4 evidence.
Page accounting retains thirteen controls, including `changed_tenfold_stream` and `dropped_membership_indexes`.
Both use head executables through the existing input manifests and run at full tenfold scale as well as one-times.
The changed-stream control adds one eligible record only in its disposable tenfold arm and must fail the independently computed cross-scale list comparison for that addition.
The dropped-index control removes all four active membership-family indexes and must fail the selection budget on an otherwise correct actual broker page, in every required replay mode and physical state at both scales.
Missing labels, incomplete observations, surviving controls and unrelated failures cannot produce exit 0.
`cmd/cipherd/README.md` describes the complete comparisons and causal observations.
`all` runs six modes in separate subdirectories: `plans`, `pending`, `skew`, `held`, `membership-migrate` and `page-accounting`.
It places membership before page accounting to supply that reference.
Its report keeps separate `c-hot-process`, `c-page-accounting` and `c-membership-migrate` verdicts and report paths for those executed modes only.
R4's separately allocated direct proof is `TestCipherdRereadProcess`, documented in “Actual-process reread driver” below.
There is no `reread` wrapper mode.
The membership mode includes the fresh serving-boot component and requires twenty retained controls: its original fifteen, `fresh-boot-delayed-marker`, `fresh-boot-extra-probe`, `fresh-boot-cached-fallback`, `early-active-trigger` and `first-cutover-only`.
`cmd/cipherd/README.md` describes their exact intended assertion failures and the separately named component-only entrypoint.
The component-only entrypoint writes `component-summary`, not the whole-M4 `summary` consumed here or by M3.
It cannot satisfy a standing check or replace the full membership run.


`plans` consumes `requests.test` and `store.test` in `--binaries` or its `plans` subdirectory.
It runs `TestReuseReadsWithinTheWholeCallAllowance`, `TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase`, `TestTheNewQueriesAnswerWhatTodaysAnswer` and `TestThePlanSampleRecordsEachPageVariantBatchAndTheLegacyShapes` separately.
An absent sampler executable or named test explicitly reports the missing S1 revised R13a producer as UNKNOWN.
A package pass with no named test cannot replace it.

Children start through `lib/exec-env.sh`, with a private home and an allowlisted environment.
No inherited Dispatch/Envoy token, broker configuration, Go overlay or Python startup setting crosses that boundary.
Only explicitly set disposable-server URLs are preserved: `PENDING_POSTGRES_URL`, `HELD_POSTGRES_URL`, `DEV_BROKER_POSTGRES_URL`, `MEMBERSHIP_POSTGRES_URL`, `PAGE_ACCOUNTING_POSTGRES_URL`, `LEGION_TEST_PG_DSN`, `BROKER_TEST_DATABASE_URL` and `HOT_READS_COMPARISON_DATABASE_URL`.
The last is the plan comparison's dedicated disposable server.
Existing driver restrictions on loopback, PostgreSQL version and database-creation rights still apply.
Pass these private URLs through environment variables, never command arguments or a production DSN.
The wrapper also preserves explicit Go scratch/cache locations, `GOTOOLCHAIN`, `GOMAXPROCS` and `PLAYWRIGHT_BROWSERS_PATH`.
The producer validator and its `git` checks read deployment metadata alone, so they get only the private home, locale, `PATH`, `TMPDIR` and those Go and tool locations: no database URL or other process input reaches them.

### Authorized rollout export

`index-readiness` reads `CAPTURE_DIR/readiness.json`, or the absolute `--deployment-input` file.
This is the existing producer's validator adapter, not another rollout-order implementation.
It has `source_root`, `source_commit`, `validator_command` (an argv array whose first item is an absolute executable), `declaration` and `readback`.
Both capture files must be nonempty absolute files.
The source checkout's HEAD must equal the recorded 40-hex commit and be an ancestor of its locally recorded `origin/main`.
The wrapper invokes that exact validator in that checkout, retaining its argv, source version, executable digest and exit code.
Validator exit 0 passes, 1 fails the witness, and any other exit is UNKNOWN.
The producer must require merged/applied wiring, the first compatible pin-changing apply, changed image/ReplicaSet, exact released runner image, serving database target and versions-success → migrate-success → serving-mutation order.
It must refuse pre-wiring, no-change and out-of-order exports.
No missing producer, validator or authorized export is replaced with synthetic evidence.

### Production observation export

`production` reads the nonempty authorized export at `CAPTURE_DIR/production.json`.
The export retains:

- `collection_commands`: the actual authorized collection argv arrays.
- `deployment`: the producer validator adapter above.
- `build_commit` and `sql_commit`: the merge being checked.
- `indexes`: catalog rows with `name`, boolean `indisvalid` and boolean `indisready`.
  The exact required names are `grants_enrollment_live_expiry`, `grants_request`, `grants_live_expiry`, `pending_memberships_stored_pending`, `pending_memberships_pending`, `pending_memberships_expired_stored`, `pending_memberships_expired_due`, `pending_memberships_uncomputed`, `pending_membership_entries_stored_pending`, `pending_membership_entries_pending`, `pending_membership_entries_expired_stored` and `pending_membership_entries_expired_due`.
- `statements`: the producer's merge-SQL statement-name to fingerprint map.
- `observations`: nonempty records for `reuse`, `legacy` and `pending`.

Each observation has `kind`, `statement`, `statement_fingerprint`, `build_commit`, `sql_commit`, `period_seconds`, timezone-qualified `published_at` and the complete raw `explain` array.
Every sampled SQL/build identity must match the merge and the producer's statement inventory.
The age must be nonnegative and strictly below two actual sampling periods.
Reuse charges the root Plan's `Shared Hit Blocks` plus `Shared Read Blocks` and refuses 50.
Legacy samples remain separate and do not gain an explicit-page allowance.

Each pending observation also has `replica`, `sample_id`, `variant`, `batch`, `phase` (`selection` or `loading`), `candidate_ids` and `candidate_count`.
These identities correlate a phase pair.
Selection is required for every batch, and loading is required whenever the selection is nonempty.
Both phases must name the same distinct candidate IDs, in the same order, and the count must equal their length.
Duplicate phases, duplicate IDs and multiplied counts are refused.
Loading's complete EXPLAIN envelope must include `Serialization` with its outside-root shared hit/read counters, which are added once to its Plan root.
The bounds are `C <= 101`, `S < 457`, `H <= 44*C`, `C == 0 => H == 0`, and `T = S + H <= 4900`.
Missing raw plans, producer inputs or observations are UNKNOWN; measured bound or provenance violations fail.
The wrapper neither collects production data nor supplies an unimplemented sampler/export producer.

## Pending-reader developer cases

The judge helper reads every explicit pending page before reporting absence.
Its narrow shell cases need Bash, jq, curl and Python, but no build, database or broker stack:

```bash
bash packages/envoy/scripts/judge-check.test.sh --case 'listed finds a request on page three'
bash packages/envoy/scripts/judge-check.test.sh --case 'the documented pending examples traverse every page and preserve listener refusal'
```

The second case executes both broker guides' authorized paging procedures against a disposable HTTP stand-in.
The real-process proof must separately execute those procedures and `listed` against the actual broker.

### Actual-process pending and skew proof

The `hotreadsprocess` tag adds `TestCipherdPendingProcess` and `TestCipherdPendingSkewProcess` in `cmd/cipherd`.
Run each by name on an external disposable PostgreSQL/browser worker, never in the shared issue pod.
The pending test starts the existing `dev-stack.sh --pending-proof --binaries` stack.
The Go driver reads readiness and exports through `internal/cipher/ciphertest.RigBannerExports`, which runs the canonical `lib/rig-banner.sh` decoder on a private log snapshot.
It waits for the complete banner, refuses duplicate opening lines, ignores export-looking lines outside the block and decodes shell-escaped paths without evaluating log text.
Its browser adapter reuses that exact broker, issuer and Dispatch and starts only the existing fake broker transport beside them.
The Go `Client.Pending` call and the actual Dispatch relay are both exercised, with exact source and executable identities.
The skew test also starts the actual explicitly selected baseline executable on the same broker database and public audience.
An HTTP request router records every selected destination and safe pending response; connection-level round robin is not used as routing proof.
The shell row extracts `listed` and `account_get` at the start of their declaration lines, then executes them against the actual broker.
The ordinary broker, its baseline peer and every ordinary reader run with `BROKER_PROJECT_ACCESS_URL` and `BROKER_PROJECT_ACCESS_TOKEN_FILE` absent, matching production.
The `stack/identities` row reads the actual broker environment from `/proc` and requires both settings to be absent.
No released Dispatch serves the access/person or access/projects APIs; the proof does not point either setting at its real Dispatch.

Only `visibility/hidden-candidates` and `visibility/provider-refusal` use extra actual head/control broker processes with the existing `projectaccesstest` HTTP provider.
The provider supplies synthetic project and person facts, never pending rows; each extra broker keeps the supplied executable identity, actual database, public audience and account authentication.
The first row retains 151 newer hidden candidates and requires complete ordered visible traversal (permitting short or empty nonterminal one-batch pages) and unmarked `409 PENDING_PAGING_REQUIRED` responses with neither `pending` nor `next_after`, both without a state filter and with pending plus expired.
The second row takes only the provider's project route down and starts a fresh process so its successful visibility cache cannot answer the refusal check.
The production client refuses its kept hidden answer during that outage, so both explicit filter selections must answer `500 INTERNAL`, with neither pending rows nor a cursor.
Both rows require an actual project-provider read and identify the synthetic dependency in their safe evidence.
The driver then withdraws all 151 extra candidates through their authentic pod on the ordinary broker, so they cannot alter later readers or the browser's exact 100-shown/151-unshown count.

All paths below are absolute, and every install, cache, database and output belongs under `TMPDIR`.
`PENDING_SOURCE_ROOT` is the candidate checkout with Git metadata and the supplied baseline commit locally available.
`BASELINE_SHA` is required and resolved by `internal/testbaseline.Commit`, never inferred from a branch.
`PENDING_POSTGRES_URL` is a disposable PostgreSQL server with database-creation permission and the Dispatch `vector` extension available.
The launcher creates its own broker and Dispatch databases with `strategy file_copy` and sets `jit = off` on each before either server starts.
It drops only databases it successfully created, never the input URL's database.
Do not use a session database credential or a production DSN.
The runtime needs Linux `/proc`, Bash, curl, jq, psql, Python, Bun, installed workspace dependencies, built contracts/web assets and Chromium.
No Docker, cloud credential, token-bearing Job input or production approval credential is used.

The pending-only development adapter passes a private synthetic ADC file, a loopback `HTTPS_PROXY`, its private `SSL_CERT_FILE` and an empty `SSL_CERT_DIR` to the broker alone.
The proxy tunnels only `iamcredentials.googleapis.com:443` to the owned TLS IAM stand and refuses every other authority.
Normal `OwnGoogleCredential` refreshes the synthetic ADC at its local `token_uri`, normal `NewTokenSource` mints through canonical IAM, and the existing `BROKER_DIRECTORY_URL` reaches the local Directory stand.
The required `scope/group` row checks provider reach, 101 exact tied records over two member pages, and an outsider's empty list.
No injected resolver, live Google credential or production setting/endpoint supplies the group result.

Build the contracts and web assets once on that external worker before starting a run.
The actual Dispatch process reads those assets at boot.
The runtime invokes Playwright directly with `--no-install` and builds nothing.
Its browser selection is the same as this package command, which includes those preparatory builds:

```sh
cd "$PENDING_SOURCE_ROOT/packages/dispatch"
bun run e2e -- --project=chromium --workers=1 e2e/broker-approval.e2e.ts --grep 'complete pending traversal preserves 251 requests'
```

The driver supplies the owned-stack inputs to that row itself.
Do not run the bare command above against a different stack and call it the driver's result.
The row retains safe caller JSON and screenshots, and keeps authentication state outside its output directory.
Only the three named screenshots and three caller-data JSON files leave the browser's private output directory.
The Inbox assertion runs the installed `dispatch` command at `PENDING_INPUTS/envoy-cli/bin/dispatch` as its own child process, never the repository's `bin/dispatch.ts`.
That command runs with a private temporary home and state directory, a personal token minted for the signed-in test person, and only the Dispatch settings that `runDispatch` (`packages/dispatch/e2e/dispatch-cli.ts`) sets.
It inherits no host configuration or credential.
Bun children under the driver's and command's private homes use `BUN_RUNTIME_TRANSPILER_CACHE_PATH=0`.
Its capture keeps the exit status, the approval URLs and the two 251-count assertions, and no stdout or stderr.
The driver also checks Playwright's native report for exactly one executed row, no retries/skips, and only the declared measured assertion errors.
Worker, fixture or global teardown errors make the browser proof UNKNOWN.
Process mode disables Playwright traces because traces can contain authentication headers.

From the candidate's `packages/envoy`:

```sh
go test -tags=hotreadsprocess -c -o "$TMPDIR/pending-bootstrap.test" ./cmd/cipherd
go vet -tags=hotreadsprocess ./cmd/cipherd
PENDING_ACTION=build PENDING_LABEL=head PENDING_CAPTURE="$OUT/build" \
  "$TMPDIR/pending-bootstrap.test" -test.run '^TestCipherdPendingProcess$' -test.v -test.timeout=60m

PENDING_ACTION=run PENDING_LABEL=head PENDING_INPUTS="$OUT/build/head" PENDING_CAPTURE="$OUT/pending/head" \
  "$OUT/build/head/bin/driver" -test.run '^TestCipherdPendingProcess$' -test.v -test.timeout=15m
PENDING_ACTION=run PENDING_LABEL=head PENDING_INPUTS="$OUT/build/head" PENDING_CAPTURE="$OUT/skew/head" \
  "$OUT/build/head/bin/driver" -test.run '^TestCipherdPendingSkewProcess$' -test.v -test.timeout=15m
```

Export `TMPDIR`, `PENDING_SOURCE_ROOT`, `BASELINE_SHA` and `PENDING_POSTGRES_URL` before the commands.
`OUT` is a fresh absolute output directory under `TMPDIR`.
Build mode retains the baseline's git-archived source, source-file digests, build commands/settings and executable digests.
It builds each program through `cmdtest`, and retains a test driver for head and each exact-candidate control.
The supplied binary names are `broker`, `dispatch`, `dev-oidc-issuer`, `listener`, `agent-secrets`, `agent-secrets-helper`, `natsd`, `natsprobe`, `baseline-broker` and `driver`.
Build mode also builds the installed `dispatch` command that the browser's Inbox assertion runs.
It runs `packages/envoy-client/scripts/build-dispatch-cli.sh` from `packages/pi-envoy`, as that package's build and prepack run it, into a private build directory and with a Bun metafile.
After that command exits, build mode retains three installed files with the protected copy helper:

- The shipped wrapper `packages/pi-envoy/bin/dispatch` at `envoy-cli/bin/dispatch`.
- The candidate bundle at `envoy-cli/dist/dispatch.js`.
- The exact candidate `packages/pi-envoy/package.json` at `envoy-cli/package.json`, which supplies the command's runtime host package identity.

Each control copies all three head artifacts, because a control's overlay changes only Go files, which the bundle does not read.
The manifest's `dispatch_cli` record keeps all three files' paths and digests, with the wrapper and runtime metadata source paths.
It also keeps the bundle command's argv and directory, the path, digest and `bun --revision` of the `bun` on `PATH`, the candidate source and `bun.lock` digests, and the digest of every input the metafile names, `node_modules` files included.
Run mode requires the corresponding `PENDING_INPUTS/manifest.json`, verifies source/overlay/baseline/executable identity, and refuses any missing executable.
Before any process starts, run mode also reads the `dispatch_cli` record and every digest it names again.
A manifest without that complete record, a missing or changed wrapper, bundle or runtime `package.json`, a changed source file, lock or bundle input, or a different `bun` on `PATH` makes the run unjudged.
The wrapper runs its bundle with the first `bun` on `PATH`.
The driver writes that validated `PATH` into the private browser input as `dispatch_cli_path`.
Only the owned row passes it through `runDispatch`'s `envPath` option, which restores the CLI child's `PATH` even if Playwright's launcher changes its worker's `PATH`.
Ordinary E2E calls keep the worker's `process.env.PATH` and the repository entry.
The working copy is identified by `candidate_sha256` and each control by `effective_sha256`, with every effective source-file digest retained.
`source_parent_commit` records the checkout's Git parent, not a claim that the working copy equals that commit.
Candidate programs are stamped `source-sha256-<effective_sha256>`; only the git-archived baseline is stamped with its actual commit.
The source inventory includes the module, the browser, Envoy client, broker client (`packages/cipher-client`) and contracts sources, the shipped wrapper and runtime `package.json`, guide procedures, workspace declarations and the existing held-port helpers.
Run mode never falls back to a build, an install or the repository's `dispatch` entry.

Use that label's retained `bin/driver`: the driver and Dispatch must link the same client mutation.
The commands below run both modes for every control; use a fresh `OUT` for a new build.
Every run writes one `evidence.jsonl` terminal summary after process cleanup.
Head requires every row to pass.

```sh
PENDING_ACTION=run PENDING_LABEL=truncated-continuation PENDING_INPUTS="$OUT/build/truncated-continuation" PENDING_CAPTURE="$OUT/pending/truncated-continuation" \
  "$OUT/build/truncated-continuation/bin/driver" -test.run '^TestCipherdPendingProcess$' -test.v -test.timeout=15m
PENDING_ACTION=run PENDING_LABEL=truncated-continuation PENDING_INPUTS="$OUT/build/truncated-continuation" PENDING_CAPTURE="$OUT/skew/truncated-continuation" \
  "$OUT/build/truncated-continuation/bin/driver" -test.run '^TestCipherdPendingSkewProcess$' -test.v -test.timeout=15m
PENDING_ACTION=run PENDING_LABEL=capped-legacy PENDING_INPUTS="$OUT/build/capped-legacy" PENDING_CAPTURE="$OUT/pending/capped-legacy" \
  "$OUT/build/capped-legacy/bin/driver" -test.run '^TestCipherdPendingProcess$' -test.v -test.timeout=15m
PENDING_ACTION=run PENDING_LABEL=capped-legacy PENDING_INPUTS="$OUT/build/capped-legacy" PENDING_CAPTURE="$OUT/skew/capped-legacy" \
  "$OUT/build/capped-legacy/bin/driver" -test.run '^TestCipherdPendingSkewProcess$' -test.v -test.timeout=15m
PENDING_ACTION=run PENDING_LABEL=appended-mixed-prefix PENDING_INPUTS="$OUT/build/appended-mixed-prefix" PENDING_CAPTURE="$OUT/pending/appended-mixed-prefix" \
  "$OUT/build/appended-mixed-prefix/bin/driver" -test.run '^TestCipherdPendingProcess$' -test.v -test.timeout=15m
PENDING_ACTION=run PENDING_LABEL=appended-mixed-prefix PENDING_INPUTS="$OUT/build/appended-mixed-prefix" PENDING_CAPTURE="$OUT/skew/appended-mixed-prefix" \
  "$OUT/build/appended-mixed-prefix/bin/driver" -test.run '^TestCipherdPendingSkewProcess$' -test.v -test.timeout=15m
```

A control's test exits nonzero when that mode has measured failures; an unaffected mode exits zero.
Its terminal `control=CAUGHT` requires exactly its declared `must_fail` rows and every declared `must_pass` row.
An absent terminal event, missing row, skip, build/start error or unrelated failure is unjudged.
The summary's `setup` names the last setup step the run entered: `inputs`, `stack`, `sign-in/1` to `sign-in/3`, the `seed/` steps (`launcher-login` and `enroll`, each with its issuer `/mint`, then `ask`, `shape`, `clone` and `corpus-facts`), and `done` while measured rows run.
Pending mode's extra visibility rows enter `private-seed/project` for the synthetic provider and `private-seed/broker` for its first actual broker, then repeat the authentic seed steps through `clone`.
The refusal check enters `private-seed/refusal-broker` for a fresh process with the provider's project route down.
After both measured rows, `private-seed/cancel` withdraws every private candidate through its pod on the ordinary broker, then returns to `done`.
A failed sign-in or issuer mint adds a fixed error kind (`transport`, `status` or `answer`) and, when a response was received, that request's HTTP status; no answer body, error text or credential is kept.
The field explains an UNKNOWN run and never changes its verdict.

| Control label | Required failures; every other named row must pass |
| --- | --- |
| `truncated-continuation` | Pending: `go-client/251`, `dispatch/v1`, `dispatch/v2`, browser fake/real ids-URLs and Needs-you, and installed Envoy Inbox. Skew: `new_new_new`, `new_then_old_complete`, their `dispatch/` counterparts, `later_failure`, `dispatch/later_failure` and `caller_cancellation`. |
| `capped-legacy` | Pending: browser `approval/100-151-current-once`; unmarked overflow and visibility rows must pass because their bounded probe is independent of the capped `PendingForApprover`; skew: none, all rows must pass. |
| `appended-mixed-prefix` | Skew: `new_then_old_complete` and `dispatch/new_then_old_complete`. Pending: none; all rows must pass. |

The pending assertions cover 0/1/99/100/101/251 records, clamped/zero limits, timestamp ties, exact cursor/terminal scope, complete unmarked 200 answers through 100 and `409 PENDING_PAGING_REQUIRED` above 100 with neither `pending` nor `next_after` under both state selections, actual Go/v1/v2 readers, scoped private visibility and provider-failure refusal, fresh group-member/outsider paging, approver/state isolation, shell page-three membership, both marked guide procedures and listener refusal.
The browser's required terminal event separately records fake and real exact IDs/URLs, Needs-you 251, the installed `dispatch` command's Inbox and the signed-in approval page's 100 buttons, current record once and 151 unshown.
The approval counts are read with `settledValue` until two tuples agree, including a stable wrong tuple, so the capped-legacy control records a measured FAIL rather than a setup timeout.
Skew separately requires old-complete without a cursor, head/head/head and head/base prefix replacement through both the Go client and actual Dispatch, a full terminal 100-row page, whole-read later failure and cancellation errors on the frozen canonical corpus.
Direct timestamp/state fixture preparation proves read semantics only; it is not evidence for an ending writer or notification.
Each authentic seed pod logs in with a projected token bound to its own runtime ID and enrols itself under that login, as `agent-secrets enroll --pod` does, because the broker lets a pod's own token login enrol that pod alone.
The canonical corpus and the private-project candidates are clones of the first request each such pod asks.

Run both inventories and the guarded executable-writer check externally as well:

```sh
go test ./internal/textcheck -run '^TestEveryPendingReaderHasItsTraversalOrCompleteContractTest$' -count=1 -v
go test ./internal/textcheck -run '^TestEveryRequestStateWriterHasItsHeldReadWakeBehavior$' -count=1 -v
go test ./internal/textcheck -run '^TestEveryProgramFileIsWrittenUnderTheForkLock$' -count=1 -v
```

The baseline source helpers are shared with the existing multiprocess compatibility tests in an untagged helper-only test file.
Their bodies, the multiprocess builder's memoization and its audit/bootstrap cases are unchanged.
Check both selections and compile both tagged test binaries externally:

```sh
# repository root
bash .github/scripts/go-tagged-tests.sh hotreadsprocess packages/envoy/cmd/cipherd
bash .github/scripts/go-tagged-tests.sh multiprocess packages/envoy/cmd/cipherd
bash .github/scripts/check-ci-filters.sh generate "$OUT/ci-filters.yaml"

# packages/envoy
go test -tags=multiprocess -c -o "$TMPDIR/cipherd-multiprocess.test" ./cmd/cipherd
go test -tags=multiprocess ./cmd/cipherd -run '^TestTheMergeBaseBrokerServesOnTheHeadSchema$' -count=1 -v
go test -tags=multiprocess ./cmd/cipherd -run '^TestAMergeBaseAndAHeadBrokerExcludeEachOtherOnEveryLockClass$' -count=1 -v
```

The two unchanged compatibility cases retain the audit harness's disposable-database and binary inputs documented above.
They do not consume the pending driver's manifest in place of audit inputs.
The hot-reads compilation command is the earlier `go test -tags=hotreadsprocess -c` command.
The filter-generation check accounts for the new `//ci:reads` and `//ci:builds` declarations without editing generated metadata or a selector.

## e2e-local.sh

Runs the local listener against a throwaway NATS server it builds and runs
itself (`internal/testnats/cmd/natsd`), so it needs no container runtime. It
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

The script checks the INFO caller record for the accepted direct send and the
WARN records for a send to an unknown session and a role publish without a
source session. It matches the route, the target session or topic, and the
outcome and HTTP status in `listener.log`. Each record carries a generated
`request_id`, the loopback `peer` address and port, and `credential: "none"`.
None carries a message, payload, payload summary, or payload reference.
The response and bus-envelope checks still verify the message contents.

Before any other sends or the core capture, the stored-wake section checks five
steps against the fresh listener and NATS: the retained `listener_ready` is on
the shared subject alone and the unknown-project agent counter starts at zero;
an unheld `legion-acme-acme-1-reviewer` publish with `keep: false` stores a role
wake on the shared and `acme` subjects; a send to an unregistered session whose
Legion registry entry names `acme`, with no answering project record, stores
both agent-wake copies; a send to a never-seen session with no registry entry
stores a shared-only wake and raises `agent_message`/`no_entry` from zero to
one; and a publish to `notifications.legion.acme.wake` answers 400 naming that
subject and stores nothing new.
Both pairs must be the same envelope except for their topic.
The Bun helper reads subject counts with JetStream `STREAM.INFO`
(`subjects_filter: notifications.legion.>`) and stored envelopes with
`STREAM.MSG.GET` (`last_by_subj`), polling for each asynchronous wake inside a
15-second bound rather than reading core-subscription lines or listener logs.

When NATS stops, the listener refuses a send with `503`,
`{"error":"envoy: the message bus did not answer: …"}` and `Retry-After: 1`.
The script checks the refusal over curl and through `createEnvoyClient` within
the client's five-second deadline. The client raises an
`EnvoySendUnconfirmedError` with its resend key and the listener's 503
`EnvoyApiError`, rather than timing out. This step runs last because it stops
the run's NATS.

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
- `bus-down-client-error.json` — the `EnvoySendUnconfirmedError` the real client raised for it

The OS chooses the NATS and listener ports, and each URL is built from the address
its own process reports. natsd listens on a loopback address it claims for itself
(a `127.a.b.c` other than 127.0.0.1 on Linux, 127.0.0.1 elsewhere), so no client of
another stack on the machine reaches it. `E2E_NATS_PORT` or `E2E_PORT` sets a port
explicitly: it is used as given. An `E2E_PORT` already in use fails the run with
`address already in use`. An `E2E_NATS_PORT` another program holds on 127.0.0.1
does not stop the run on Linux, where natsd serves that port on its own address;
off Linux it fails the same way. The session opens no port: it registers with
none, which a listener now refuses above 0, and takes its messages from its own
NATS consumer. The NATS server is a process of this checkout's own build,
stopped on exit with the listener and the two fake clients. CI runs it as the
`envoy-e2e-local` job of `.github/workflows/ci.yaml` on every change that reaches
a file the run reads (`//.github/ci/jobs:envoy-e2e-local_steps` holds them).

## scrub-github-fixture

Scrubs one recorded GitHub webhook body (JSON) for the load corpus
(`fixtures/github/recorded/`), so the body holds no real host, login, email or id. It reads the body
from a path, or from standard input with none or `-`, and writes the scrubbed body to standard
output in jq's own form (two spaces of indentation, the keys in their input order).

```bash
packages/envoy/scripts/scrub-github-fixture <body.json> >scrubbed.json
```

Each `login` and `username` value becomes `scrubbed-login-<n>` (a `[bot]` suffix kept).
Every word of another string that is such a login, in any letter case, becomes the same value, except in a URL's scheme or authority, in the `git@` user of a `git@<host>:<path>` address and in GitHub's fragment prefixes `#issuecomment-`, `#discussion_r` and `#pullrequestreview-`, which name no user; a login before `.git` (`<login>.git` in a clone URL) is such a word.
A URL's authority, after its userinfo, ends where the generator's scan ends one: at its path, query or fragment, at whitespace, a quote, an angle bracket, `[`, `]`, a backtick, `{`, `}`, `|`, `\` or `^`, or after an IPv6 address in brackets and an optional `:<port>`, so the `<login>` of `[https://github.com](<login>/repo)` is such a word.
Each URL's host, and the host of each
git address (`git@<host>:`, `ssh://git@<host>` and an organization's `org-<digits>@<host>:`), becomes
`example.invalid`, with `git@` kept and the organization's id mapped as below.
Each email becomes `<scrubbed login>@example.invalid`.
A GitHub noreply email, including `<digits>+<login>[bot]@users.noreply.github.com`, reuses the
login's number without its numeric prefix or `[bot]` suffix.
Each number under an `id` or `*_id` key becomes `1000000 + <n>`, and each string under a `node_id` or
`*_node_id` key becomes `SCRUBBED_NODE_ID_<n>`. The same input value takes the same output value
everywhere in one body. An id value also maps as a whole numeric token in a string, including URL
paths and queries, `org-<digits>@` users and noreply address users; known id forms without a field get a
new fixed value, and a whole string equal to a node id takes that node id's value. Issue, pull
request, milestone and attempt URL numbers, avatar versions, ports, diff hunk headers and the SPDX
slug's version in a repository's `license.url` (`/licenses/gpl-3.0`) stay; in other text, every number
equal to no id stays too. SHA letter-and-digit runs and the hex references in a
`compare/<hex>...<hex>` URL keep their bytes, even an all-digit SHA reference.
A workflow job's whole `GitHub Actions <n>` runner name is also an id form when <n> equals that
job's `runner_id`; its number takes the runner id's fixed value.
The id rewrite reads the text as it came in, as the id checks do.
It writes each login's word as the login's value and keeps each email whole, so an id never changes a login's or email's digits.
The host and email rewrites that follow replace a whole host or email, and no login is rewritten after the id rewrite, so no later rewrite turns a number the id rewrite wrote into another.
A run of sentence or markdown punctuation (`.` `,` `)` `]` `'` `` ` `` `*` `!` `?` `;` `:`) that ends a URL is no part of the URL, so the number before it is read as a path segment or query value like any other, and the punctuation stays.

It refuses a body it cannot scrub whole, writes nothing, names each field (its jq path) on standard
error and exits 1: a URL that carries userinfo other than `ssh://git@`, an IP address, a
`<user>@<host>:` address whose user is neither `git` nor `org-<digits>`, a digits-only URL path
segment or query value outside a known id or non-id context whose number equals no id in the
body, and an id-equal numeric token outside a recognized id form in a field a consumer reads.
When no such rule refuses the body, it writes the body it would write to its work directory, runs the corpus generator's scan on it (`webhook-corpus scan`, `loadtest/cmd/webhook-corpus/README.md`) and refuses each finding the same way, `<field>: <what>` as the scan prints it: a host other than `example.invalid`, a string shaped as a credential, or a login it did not write.
The scan reads a dotted name left outside a URL's scheme and authority, an email or a git address as a host when its last label is a top-level domain in the public suffix list's ICANN section, or `.internal` or `.local`, so `github.com/octocat` or `mycompany.de` in a text, and `github.com` after an `@` that begins no email, as in `<name>@github.com`, are refused.
Such a name is found wherever it starts, after a `.`, a backtick or a `]` too, and a `\.` (an escaped period) parts its labels as a `.` does, so the rest of a host that a URL's rewritten host leaves (``https://example.invalid`.corp.mycompany.com``) is refused.
A label may hold letters of any script, and `。` (U+3002), `．` (U+FF0E) and `｡` (U+FF61) part labels as `.` does.
The scan converts the name with `golang.org/x/net/idna` before the public-suffix lookup, so `evil.рф` is looked up as `evil.xn--p1ai` and refused as `evil.рф`, as are `evil.中国` and `evil。de`, and it refuses a name that cannot be converted, such as `ab--cd.zz`, whose label has `--` in its third and fourth places.
The scan reads a URL's path, query and fragment as it reads any other text, so the `notes.md` of `https://github.com/o/r/blob/main/notes.md` is refused.
The scrub rewrites a host only where it stands as a URL's authority, an email's host or a git address's host, so the scan is the only guard against a host written inside a path, as in `https://example.invalid/redirect/evil.de/x`.
A name that equals a file-name token of the scan's exemption list, whole and as written (`README.md`), is no host, and a file name that a recorded body needs, in a URL's path as in any other text, passes only as such a token; the rule and the list live in `loadtest/cmd/webhook-corpus/scan.go`, so one rule refuses a host in the scrub and in the generator.
A scan that cannot run (no Go, a build error, a scan that exits 2) refuses the body too, writing nothing: `could not run the generator's scan`, with the first line of its error.
It also refuses a login made only of digits (a `login` or `username` value, less a `[bot]` suffix), and an email in a text whose user, less a `<digits>+` prefix and a `[bot]` suffix, is made only of digits, printing no email: the scrub cannot tell such a word from a number.
Field paths match case-insensitively for
ASCII letters, including strings nested in the number fields consumers stringify; the scrub refuses
rather than change their nonidentity values. An input that is not one JSON object also exits 1, and
a usage error exits 2. It needs jq 1.7 or later.
It also needs the generator's scan: the built generator binary that `WEBHOOK_CORPUS` names when it is set, or else Go, to `go run ./loadtest/cmd/webhook-corpus scan` from `packages/envoy`.

A URL's userinfo runs to the last `@` before its path, query or fragment, as URL parsers read it, so a URL whose user is an email or whose password holds an `@` is refused whole, and no refusal prints a part of either.
A URL glued to the character before it (`-https://user@host`) is refused for its userinfo too, `git@` included.

`scrub-github-fixture.test.sh` puts a recorded `check_suite` body from octokit/webhooks'
payload-examples through it and compares the output with the expected body byte for byte, reads the
same body on standard input, checks a comment's text, and checks each refusal and exit status.
It needs jq 1.7 or later, and Go when `WEBHOOK_CORPUS` is unset: it builds nothing, so each scrub it runs takes the scrub's own `go run` of the generator.
Its Bazel target, `scrub_github_fixture_test`, holds the generator binary in its data and sets `WEBHOOK_CORPUS` to it, so each scrub there runs that binary.
CI runs it in the `envoy-go-checks` job (`.github/workflows/ci-job-envoy-go-checks.yaml`).

## e2e-refill.sh

Proves on the real listener and a NATS server of its own (`internal/testnats/cmd/natsd`, its file
store under the output directory) that the listener keeps its copy of a bucket while it reads the
bucket again, and that its two list routes refuse, with no active-sessions sample, while it cannot
stand behind that copy (INFRA-261). `internal/testnats/cmd/refillrig` does the work a shell cannot
do quickly: it seeds the session and interest buckets, through the listener's
`POST /v1/interests/subscribe` and straight into the buckets, deletes and recreates a bucket,
polls `GET /v1/sessions`, `GET /v1/interests/` and `/metrics` as fast as they answer, and judges
each scenario from those polls beside the listener's own log lines.

```bash
packages/envoy/scripts/e2e-refill.sh [--scenario reread|interrupt|refuse|recreate-live|all]
```

The listener's watcher reads its bucket's stream every 2 s, so it finds a recreated bucket itself
and starts the read of the new bucket at once. The `reread` and `interrupt` scenarios observe that
read of a whole bucket, so the rig stops the listener (`SIGSTOP`) while it deletes, creates and
fills the bucket, and continues it once the bucket is full, just after a tick of the listener's
30 s self-health monitor, so no tick falls while the listener is stopped.

- `reread`: registers 3,000 `old` and 3,000 `both` sessions, then recreates the session bucket
  holding `both` with changed titles and 3,000 `new`, the interest bucket the same way with changed
  directories, and the session bucket again with the very records it holds (only its creation time
  changes). Each new bucket carries 100,000 delete markers among its records, so the read outlasts
  many list answers. Every `old` and `both` row must be listed until the read's completed
  `cache warm-up` line, a delivered row never goes back, and the list is exactly the bucket after
  it.
- `interrupt`: on a 41,000-record session bucket, stops NATS the moment the read of the new bucket
  begins (its `bucket was recreated; its cache is re-read` line), either with `SIGSTOP` until the
  scan times out (or the watcher ends) and then `SIGCONT`, or with `SIGKILL` and a restart
  (`--interrupt-by stop|restart`, both by default). Nothing may be removed until a later read,
  which the listener starts itself, completes and sweeps; the verdict names which incomplete
  outcome the log shows.
- `recreate-live`: recreates the session bucket under a running listener, 26 to 28 s before a
  self-health tick, so the tick cannot be what reads it, in two shapes: an old stream shorter than
  the new one, and one longer (the old bucket's records written three times). The old bucket has a
  60 s `MaxAge` (the listener adopts a bucket's), 1,000 `same` and 1,000 `chg` sessions, and `hb`,
  whose old record expires 3.5 s after the recreate; the new one holds `same` unchanged, `chg` with
  changed titles, 1,000 `new` and `hb` renewed. The recreate lands between two of the watcher's
  stream probes, and NATS is stopped for 4 s from the watcher's `bucket was recreated under its
  watcher` line, so `hb`'s old record expires after the copy stopped following and before the read
  delivers its renewal. Each shape passes when the watcher logs that finding and completes the read
  of the new bucket before the tick, with no self-health failure or rebuild; every `GET
  /v1/sessions` answer lists every record of the old copy, `hb` included, until the read completes;
  none answered before a line says the copy stopped following lists records only the new bucket has
  while lacking others it held (a consumer nats.go moved onto the new stream resumes past the
  sequences the old one covered); and once the read and the fill are done the list is exactly the
  new bucket. A listener that finds a recreate only by the self-health tick's `Check` fails both
  shapes: the longer one shows nothing of the new bucket before the tick, the shorter one part of
  it. `refillrig recreate -fill-log` records when each record of the fill was acknowledged, so a
  read that begins before the fill is done is judged against what the bucket held. NATS sends the
  first 2 MB of the new bucket at once, without waiting for the listener (the push consumer's
  flow-control window). In an agent pod with 2 CPUs it had sent all 3,001 records about 18 ms after
  the read began, and the stop on the finding line came 0.2 to 24 ms after that line. A stop that
  comes after the send holds nothing back, and the shape is `INVALID`: the one at 24 ms was. So a
  shape that is `INVALID` runs again on a fresh NATS and listener, up to three attempts in all, with
  a later attempt's evidence in `recreate-live/<shape>-attempt-<n>`. A missed window is never a
  pass, so another attempt changes no judgement. A `PASS` or `FAIL` on a later attempt says so and
  quotes the `INVALID` reason of each earlier attempt. Three `INVALID` attempts give `INVALID`, with
  all three reasons.
- `refuse`: a start on 40,000-record buckets, where every list answer is the refilling `503` with
  `Retry-After: 5` or the whole bucket and no gauge has a sample while its list refuses; NATS down
  past the 2-minute stale bound, where both lists answer the refilling `503` and `/metrics` has
  neither gauge's sample, then a complete `200` within 30 s of NATS's return with both gauges equal
  to the lists; and empty buckets, which answer `200 []` and `0` samples. The outage waits out the
  real bound, which the listener has no setting for, so the scenario takes about four minutes.
  `--during-refuse <command>` runs while both lists refuse and `--after-refuse <command>` once they
  are whole again, each with `bash -c`, `ENVOY_URL` and `REFILL_RIG_ROLE`, `REFILL_RIG_HOLDER` (a
  registered session whose topics make it that role's holder), `REFILL_RIG_SESSIONS` and
  `REFILL_RIG_DIR` exported, so another client (an MCP host, Dispatch) is checked in the same
  window; their output is in `refuse/during-refuse.log` and `refuse/after-refuse.log`.

Each scenario prints `verdict <scenario> PASS <what it saw>`, `FAIL <reason>`, or
`INVALID <reason>` when the run missed the window it was there to observe (no poll inside the read,
a scan that finished before the interruption, a read that began before the bucket was filled, a
self-health tick inside the read of `recreate-live`), which is never a pass.
`recreate-live` runs an `INVALID` shape again, up to three attempts (above).
It exits 0 when every verdict passes, 1 on a `FAIL`, and 4 on an `INVALID` with no `FAIL`.
`--listener-bin` and `--natsd-bin` run other builds, such as the merge base's listener for a negative control.
A natsd given with `--natsd-bin` must honor `-a` and `-p`:
the run claims its address, passes it with `-a` at each start, and refuses a server that reports another host.
The evidence (each scenario's listener and NATS logs and every poll, one JSON line each) goes to `--out`
(default `$TMPDIR/envoy-e2e-refill`).
`E2E_REFILL_NATS_PORT` (14232) and `E2E_REFILL_PORT` (19030) move the ports.
NATS listens on a loopback address the run claims for itself
(`lib/nats-host.sh`: a `127.a.b.c` on Linux, 127.0.0.1 elsewhere) and is restarted on that address,
so its URLs in the output name that address.

A record's set and variant are in what the listener keeps of it: the session id names the set, a
session row's title (`refill <set> <index> v<n>`) and an interest row's directory
(`/refill/<set>/v<n>`) name the variant. The listener drops a registration's topic that no stream
subject captures, so no seeded record carries its variant in a topic. `refillrig register` asks for
each session's own consumer, as a plugin does: the listener refuses a registration that asks for
none unless it comes from `@sjawhar/pi-envoy` 14.1.0 or later, and the rig names no plugin.

A full run takes about ten minutes. CI runs it as the `envoy-refill` job of
`.github/workflows/ci.yaml` on every change its `envoy_refill` filter matches.

## check-session-consumer-list.sh

Proves on a real listener and a NATS server of its own (`internal/testnats/cmd/natsd`) that the
listener's session consumer sweep reads the stream's whole consumer list when the server reports
list positions as missing or as an unnamed stand-in, deletes the consumer of a gone session it
reaches with the floor that consumer stood at, deletes nothing it was not handed, and deletes
nothing when the list is refused. A clustered nats-server v2.15.1 reports each position of a list
page in `consumers`, `missing` or `offline`, and a consumer all of whose peers are offline as a
record with an empty name beside its name in `missing`; a read that counts only the answered
records stops at a page of missing names and asks the next page too early after a mixed one.

```bash
packages/envoy/scripts/check-session-consumer-list.sh --listener <listener binary> --work <new dir> \
  [--case missing-only|boundary|refusal|all] [--natsd-bin <path>]
```

The listener reaches NATS only through `refillrig listproxy`, a relay that passes every byte on
unchanged but the answers to `$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS`, which it rewrites by a
rules file the script moves into place before each listener run. A natsd of one server announces no
other address, so the listener cannot go around the proxy. The rewritten answers are controlled
protocol input, shaped as the server shapes them, not a reproduced cluster outage: a stand-in is
built as the server builds one, with the cluster of the captured stand-in in
`internal/bus/testdata/consumer-list/all-offline.json`, and a refusal is the server's own error page
for a cluster with no meta leader. Every rewritten entry of the proxy's log says so.

Before the cases, a first listener registers 255 `live` sessions through its route
(`refillrig register`), which creates their consumers, and `refillrig stale` creates the consumers
of 257 `stale` sessions straight on NATS, as the listener creates one, with no session record, so
the sweep reads them gone. `refillrig stale` first publishes 264 messages on the stream, and each
stale consumer starts at a sequence of its own inside them, so each has a floor no other stale
consumer has. In the server's list order (by name) the listener's
durable is at position 0, the live consumers at 1 to 255 and the stale ones at 256 to 512. Each
case snapshots the stream straight from NATS (`refillrig snapshot`: every consumer with
the floor a delete records, and each session's resume record), checks that layout
(`refillrig listrules`, `INVALID` where it differs), starts the listener with
`ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL=30s`, stops it once its sweep's first line is logged,
snapshots again and judges (`refillrig listjudge`):

- `missing-only`: positions 256 to 511 reported missing (the stream must hold 513 consumers). The
  listener's reads ask offsets 0, 256 and 512, each read whole; the stale consumer at 512, the only
  one it is handed, is deleted and its session's resume record holds that consumer's floor and the
  stream's identity; no missing consumer is deleted or given a resume record; every live consumer
  and the durable stand.
- `boundary`: the live consumer at position 100 replaced by a stand-in and reported missing, every
  position after 256 reported missing. The next offset is still 256 and the stale consumer there is
  deleted with its floor recorded; a read that counts the stand-in's empty name asks 257 and skips it.
- `refusal`: the list's first page refused. The sweep logs that it could not list the session
  consumers, naming the refusal, deletes nothing and records nothing, and the grant probe's page
  (offset 2147483647, past the list's end) passes unchanged. The probe comes with the kept-role
  sweep's first pass, inside 5 minutes of the start, so the case waits up to 330 s for it; a run
  that saw no probe is `INVALID`.

Each case prints `verdict <case> PASS <what it saw>`, `FAIL <reasons>`, or `INVALID <reason>` when
the layout differs or the run missed what it was to observe, which is never a pass. It exits 0 when
every verdict passes, 1 on a `FAIL`, 4 on an `INVALID` with no `FAIL`, 2 on a usage error and 3
when the environment cannot run it. The work directory must be new or empty, and keeps the
evidence: `command.txt` (the command line, the checkout's revision, the listener's SHA-256 and Go
build information), `verdicts.txt`, `listproxy.jsonl` (each list request with its offset, the
rules' case, what was rewritten, and the server's own and the delivered answers), `nats-1.log`,
`setup/listener.log`, and for each case its `listener.log`, `before.json`, `after.json`,
`rules.json` and `judge.commands`, which judges the evidence again. `--listener` takes any build,
such as one whose consumer list reads as the merge base's for a negative control.
`CHECK_SCL_NATS_PORT` (14242) and `CHECK_SCL_PORT` (19040) move the ports, which differ from
`e2e-refill.sh`'s so both run on one machine. The two scripts start and stop NATS and the listener
through the same helpers, `lib/listener-rig.sh`.

A run takes 2 to 10 minutes, mostly waiting: the refusal case waits up to 330 s for the grant probe,
and in an agent pod, where the probe came early, the whole run took 2.5 minutes. No CI job runs it.

## dev-broker.sh

`dev-broker.sh` starts the local broker stack.
See `docs/site/src/content/docs/broker/guides/run-locally.md` for setup.
Without `DEV_BROKER_POSTGRES_URL`, the script uses the `dispatch-pg` container from `dev-postgres.sh`.
`dev-postgres.sh` refuses to start a stopped container created without `pg_textsearch.compress_segments=off`;
it prints the commands to preserve its databases and move them to a container with the setting.
The broker script waits for TCP (`pg_isready -h 127.0.0.1`) before it creates its database.
The image's temporary setup server can answer on the Unix socket while Postgres's TCP port, which the broker connects to, remains closed.

`lib/rig-banner.sh` reads this script's banner, and `dev-stack.sh`'s and `dev-airlock.sh`'s, from the banner's own block of the log alone, once its last line is written, and refuses a log that holds the banner's first line twice.
`approve-check.sh` reads its `dev-stack.sh` banner through that reader but leaves `PATH` unchanged.
A refused banner stops that check with an `UNKNOWN` step: exit 3, or exit 1 if an earlier step failed.

`dev-broker.test.sh` uses stand-in `docker`, `psql`, `go` and `curl` commands.
CI runs this harness in `.github/workflows/ci-job-envoy-go-checks.yaml`.

## dev-airlock.sh

Brings up the whole local surface the airlock's checks run on, with no container
runtime and no cluster, and prints the exports a check needs. It runs
`dev-broker.sh` for Postgres, `dev-oidc-issuer`, the six built binaries and that
script's own broker, and reads what it printed, rather than starting any of that a
second time. On top it starts a `cmd/dev-proxy-stands` of its own (the stand-in
services S and T, the GitHub, Google and Microsoft endpoints and the AWS service, the `ca` stand,
the stand-in of Certificate Authority Service, and the anthropic kind's Admin API at
`api.anthropic.com` with the IAM `generateIdToken` and Anthropic token exchange the broker mints
its tokens at), which is a second such process: `dev-broker.sh` starts one too, for the GitHub its
own `github-app` secrets mint at, and this script points nothing at that one. It then writes a
profiles file (`BROKER_PROFILES_FILE`, in the kinds form: a `kinds` list of a test kind for each
stand-in and the `anthropic` kind as the deployment writes it, the `github-app` secret's profile,
`AIRLOCK_PLAIN_GITHUB` of an untagged copy of that App, and the narrowed anthropic secret's
profile) and a memory store whose secrets each name their kind in a `proxy` tag, gives the
`ca` stand the profiles file's hosts as its policy, starts **two** broker processes on a database
of their own with the whole `BROKER_AIRLOCK_*` block and the proxy chain's settings, puts one TCP
front
over both brokers' API ports and one over both proxy ports (`dev-airlock-stands
front`, round-robin per connection), and enrols one pod session the way the Legion
daemon does — a service login at `POST /v1/launcher-credentials/token`, then
`POST /v1/enrollments` of kind `pod` — so `agent-secrets self` answers `kind: pod`.
It keeps that session's lease alive for as long as it runs, with the renewer the
Legion worker shim gives a pod: `agent-secrets renew --pod-token-file` on the pod
token `dev-oidc-issuer` rewrites in place. The broker ends a session whose lease
(`BROKER_LEASE_SECONDS`, 900 seconds by default) passes unrenewed, and every grant
of it with it, so without the renewer a check that holds a grant for longer would
have its calls refused 407 midway.

Each broker takes its proxy's intermediate from the `ca` stand (`BROKER_PROXY_CA_POOL`,
`BROKER_PROXY_TEST_CA_URL`), as a production pod takes it from its pool, and the script
waits for each broker's `proxy intermediate` line: every call a check makes through the
proxy verifies a chain of test root, test intermediate and leaf. `AIRLOCK_CA_CERT_FILE`
is a file of the stack's two roots, that test root and the stands' own authority, which
a client of the stack trusts; `PROXY_ROOT_FILE` is the test root alone. The brokers and
the `ca` stand date their certificates by one clock file, `PROXY_CLOCK_OFFSET_FILE`
(`BROKER_PROXY_TEST_CLOCK_OFFSET_FILE`), which holds `0s` until a check writes another Go
duration into it. `PROXY_CA_URL` and `PROXY_CA_POOL` name the stand and the pool,
`PROXY_STANDS_CA_CERT_FILE` and `PROXY_STANDS_CA_KEY_FILE` the stands' own authority, which
a check can mount as a broker's self-signed pair.

```bash
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" packages/envoy/scripts/dev-airlock.sh
```

Everything it makes lives under `${TMPDIR:-/tmp}`, as `dev-broker.sh`'s work
directory now does. Each bound host (`s.airlock.test` and the rest) listens on port
443 of a loopback address of its own, because the airlock refuses a request whose
`Host` header is not its CONNECT target and a client writes the port into that
header for every port but 443. The airlock's secrets are owned by the service the
enrolled pod runs as, so its requests for them are granted at once; the
`azure-login` secret and the two `anthropic-federation` secrets
(`AIRLOCK_ANTHROPIC_NARROWED`, `proxy-narrowed=true` with one profile of the kind's three
`allow` rows, and `AIRLOCK_ANTHROPIC_KIND`, with none) are human tier, and the exports
name the approver and the sign-in URL a check approves them with. `api.anthropic.com`
resolves to the Admin API stand on 127.0.0.6 (`BROKER_AIRLOCK_TEST_RESOLVE`), and the
broker mints at the IAM and token exchange stands (`BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL`,
`BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL`); a POST of `{"expires_in": <seconds>}` to
`AIRLOCK_ANTHROPIC_ANSWER_URL` changes the lifetime the exchange answers.

Options: `--keep-values` and `--no-kind`, the two negative controls
(`BROKER_AIRLOCK_TEST_KEEP_VALUES` and `BROKER_AIRLOCK_TEST_NO_KIND`),
`--idle-seconds N` (`BROKER_AIRLOCK_IDLE_SECONDS`; check k9's control sets 60),
`--one-broker`, and `--help`. A usage error exits 2.

`dev-airlock.test.sh` proves the driver's own decisions behind fake binaries — the
work directories under `TMPDIR`, two brokers with the whole airlock block on one
database, each taking its intermediate from the `ca` stand on the one clock file, the stand's
policy given before the brokers start, the file of both roots, the profiles file in the kinds form
with every secret but the plain App behind a kind of it by its `proxy` tag, the `anthropic` kind as
the spec writes it and its two secrets tagged and bound, one front over each pair of ports, the
options reaching the brokers, the enrolment written beside the session key, the session's renewer,
the usage error, and the cleanup stopping everything it started — with no real Postgres, no network
and no Go build; CI runs it in the `envoy-go-checks` job
(`.github/workflows/ci-job-envoy-go-checks.yaml`).

`dev-airlock-lease.test.sh` proves the renewer works on the real stack: it starts
the stack with one broker and `BROKER_LEASE_SECONDS=91`, the shortest lease the
broker starts with at its default sweep, holds one 30-minute grant of
`AIRLOCK_DEMO_TOKEN`, and calls S through the proxy front at once and again three
leases later. Both calls must reach S with the real value, and the session must still
be the one enrolled, with a later lease. It prints a `PASS:` or `FAIL:` line for each
and ends `dev-airlock-lease: passed` or `dev-airlock-lease: failed (<n> of <m>)`. It
needs what `dev-airlock.sh` needs, takes the stack's start plus about five minutes,
and is not part of CI. Without the renewer, the second call is refused 407 "grant is
expired, revoked, or its session ended".

## proxy-chain-check.sh

Runs the checks of the proxy's chain on the local stack (`dev-airlock.sh --one-broker`)
and prints, for each property, what it expected beside what it got, in the same result
block as `judge-check.sh`. It moves the stack's clock by writing `PROXY_CLOCK_OFFSET_FILE`,
so it drives days of a broker's life without a restart, and makes each call at a moved
clock with `openssl s_client` under `agent-secrets`, through the grant's own proxy URL,
verifying the chain the broker presented against the test root alone at that moment
(`-attime`). A step that needs another broker starts one beside the stack's, with the stack
broker's environment (`lib/exec-env.sh`), and points the two fronts at it. The stack's start, its
banner reading and the extra-broker launch are `lib/check-stack.sh`, which `judge-check.sh`
sources too; `judge-check.test.sh` tests that file, with no stack, and that `judge-check.sh`'s
report of a run that evaluated no property says `UNKNOWN` and fails.

```bash
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" packages/envoy/scripts/proxy-chain-check.sh [k27|k21|compat]
```

- `k27`, the default: the first call's leaf chains through an intermediate to the test root
  and lasts at most 25 hours; at 5 days and 1 minute the broker logs a new intermediate and
  the call succeeds; with the `ca` stand failing from day 4, the leaf at 6 days and 12 hours
  ends no later than the old intermediate; when the stand answers again the broker logs a
  new intermediate; a second process is not ready while the stand fails; a broker rolled onto
  a profiles file with a new host before the stand's policy names it is not ready, and after
  the policy is applied the call to the new host succeeds. Its negative control is a broker
  with `BROKER_PROXY_TEST_RENEWAL_MARGIN=0s`, which at 5 days and 1 minute still signs with its
  first intermediate and logs no renewal.
- `k21`: a broker whose mounted `BROKER_AIRLOCK_CA_CERT_FILE` and `BROKER_AIRLOCK_CA_KEY_FILE`
  are an intermediate and its chain to its root starts, ready, and signs a leaf a client
  verifies against the root alone; its control, the same intermediate with no chain, is
  refused at start.
- `compat`: `agent-secrets` built from a release before the chain (`--old-client-ref`, the
  newest `legion-envoy-v*` tag by default), given a release that carries two roots
  (`BROKER_PROXY_RELEASE_ROOTS_FILE`), writes both into its bundle and reaches S through a broker
  signing under either; its control, a release carrying one root, cannot verify a broker
  signing under the other.

It ends `check <part>: passed`, `check <part>: failed (<n> of <m>)`, or `check <part>: UNKNOWN`
when it evaluated no property, and exits 0 only when every property passed. It needs what
`dev-airlock.sh` needs and openssl 3; `compat` also builds the old client from git. Each bound
host listens on port 443 of a loopback address, so run it where this user may bind 443 and no
other stack holds it (a container's network namespace does). `--keep-stack` leaves the stack
and the run's work directory up.

`proxy-chain-check.test.sh` proves, with no stack, the parts its verdicts rest on: its usage
errors, `call`'s reading of a transcript shaped like `openssl s_client -showcerts` output, holding
a chain made there (the client's exit, the HTTP status, the certificates presented, the leaf's
start and end and the signer's serial), the reading of a broker's `proxy intermediate` lines, the
clock file, and a report
that evaluated nothing saying UNKNOWN. CI runs it in the `envoy-go-checks` job.

## airlock-check.sh

Runs one `before_merge` check of the airlock's verification document
(dispatch://INFRA-1352/artifact/verification-md) end to end and says whether it
passed, so the implementer who records the result and the tester who re-runs it read
the same evidence. It starts the stack the check needs (`dev-airlock.sh`, with the
options that check's negative control asks for), runs the check's steps, runs the
negative control, stops the stack, and prints a result block to paste into `dispatch
result` — what the check expected, what this run observed and what the control did —
then one `PASS:` or `FAIL:` line for each property the check's outcome sentence
names and one for its control, an `UNKNOWN:` or `DEFERRED:` line for a property this
head does not build (no pass), and last `check <id>: passed`, `check <id>: failed
(<n> of <m>)`, or `check <id>: not every property judged (...)`, which exits 3.

```bash
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" packages/envoy/scripts/airlock-check.sh k3
```

`<id>` is `k1`, `k2`, `k3`, `k4`, `k5`, `k6`, `k7`, `k8`, `k9`, `k15` or `k47`.
`--keep-stack` leaves the stack and the run's work directory up to look at a failure
with, `--help` prints the usage, and a usage error exits 2. `k9` is a long run — ten
minutes of connections and two stacks, about twenty-five minutes in all; `k47` builds
two control brokers and takes about ten; every other check takes a few minutes.

`k8` runs `envoy-broker profiles check <copy> --against <the head's file> --secrets-json
<store list>` on ten copies of the stack's profiles file, the store list being the fake
store's tags in `gcloud secrets list`'s form, since a profile with no `proxy` string takes
its kind from its source's tag and the check answers 3 without them: a kind with no host,
a kind's new host, header and variable, a kind's changed `fields` (an `UNKNOWN:` line: the
named-fields slice builds them), a new row of a kind's `allow`, a new row of a profile's
`allow` inside its kind's, a kind removed, a kind naming a secret, and a file that is no
JSON. The removed kind is run twice: against the store as it is, where a secret still
tagged with that kind is refused and the copy with it, and against the store with that
kind's secrets untagged, where the copy passes and lists the kind removed. It starts a
local broker on each failing copy and reads its refusal, then gives a test key a judge
tag of 1800 seconds and reads the policy load's refusal; the head's file against itself
and the same key at 900 seconds are its control. The pull request half of k8 is the
deployment's.

`k47` is the `anthropic` kind's check: it prints the kind, and for each anthropic
secret approves its grant as the stack's person and sends, with the placeholder as a
Bearer token, the three requests the kind allows and three it refuses, then reads the
Admin API stand's, the IAM stand's and the exchange's records, the broker's call and
mint lines, the command's environment and the release answer. It runs a parent whose
`NO_PROXY` names `api.anthropic.com` (its control, a grant of another kind, keeps the
entry), a new grant whose first call meets an exchange that answers an `expires_in` of
3601, and the rules test on a copy whose kind allows `GET` alone, with
`--secrets-json` built from the fake store's tags. Its two code controls are brokers
built from a copy of this module with one defect put in, the kind's `allow` out of the
decision and the minter's lifetime bound out, started beside the stack's with its
fronts pointed at them. It judges whether the command's environment holds the placeholder
in `ANTHROPIC_ADMIN_TOKEN`. Every call names the stand's loopback address with curl's
`--resolve`, so no call reaches Anthropic.

No line it prints is a credential: a value is compared by its SHA-256 (the first 16
hex digits) and its length, and every line that compares one says so, which is a rule
of the verification document itself.

Four checks need more than the stack. `k1` scans the command's memory, and
`/proc/sys/kernel/yama/ptrace_scope` is 1 in a Legion pod, so only an ancestor of the
command may read its `/proc/<pid>/mem`: the scan is a small Python program
(`scripts/airlock/memscan.py`) that starts `agent-secrets` itself and scans the
descendant it started. `k6` and `k7` drive real clients and the real consumers:
`airlock-clients.sh` below installs `az`, `gcloud`, `pulumi` and `boto3`. `k6` signs
`az` in as an admin `az` command does under its grant (`az login --service-principal`
with the grant's federated token, in a throwaway `AZURE_CONFIG_DIR`). `k7` runs its
GitHub admin and Google Workspace calls under `agent-secrets` itself, and `gcloud`
with the operator's login as its access token file in a throwaway `CLOUDSDK_CONFIG`;
these are the check's own steps. `k7` fetches `shims/gh`, the two scripts it runs and
`gws/accounts.json`, whose read tier it reports, from `sjawhar/dotfiles` at main with
`gh api`. `k15` needs no stack: it builds the Lean model with `lake`, prints its
theorem statements and their axioms, runs the comparison fuzz test for ten minutes,
and runs exactly ten mutants through `airlock-mutants.sh`: verification k15's five Go
mutants and two model mutants, and the kinds slice's `lean-no-widen`, `go-no-widen` and
`go-override-kind-allow-only`. Each must be caught and no other may run.

Before starting `k7`, set these operator inputs. An absent or empty input is a usage
error (exit 2), reported before setup starts, and so is a broker name that is not
uppercase letters, digits and single underscores starting with a letter, the one form
`k7`'s fixtures map to a store id until their secrets take dotted names:

- `AIRLOCK_GCLOUD_SECRET`: the broker name of the operator's gcloud login, which the
  `gcloud` step reads, for example `GCLOUD_OPERATOR`.
- `AIRLOCK_GWS_READ_SECRET`: the broker name of the operator's Google Workspace
  read login, for example `GWS_OPERATOR_READ_OAUTH`.
- `AIRLOCK_GWS_ADMIN_SECRET`: the broker name of the operator's Google Workspace
  administrator login, for example `GWS_OPERATOR_ADMIN_OAUTH`.
- `AIRLOCK_GWS_TIER_KEY`: the account key in `gws/accounts.json` whose
  `tiers.read.command` the check reads, for example `operator`.

The check uses fake login values in its local store, each stored under the name the
broker reads its input's name by (lower-cased, each underscore a hyphen). These inputs
identify the consumer's existing broker names and account; they do not rename the
operator's logins. `bash packages/envoy/scripts/airlock-check.test.sh` calls the k7
fixture, GitHub admin and Google consumer boundary directly under fakes. It checks
required inputs, fake broker rules, store names, the name and reason each nested
`agent-secrets` call asks with, and consumer results without starting a stack, k8's
broker start on its own, k6's login steps (the login, the command's exit status and
the removal of their directory, after a TERM too), k6's az wrapper with an az shim
first on PATH (a shim that looks az up on PATH again must reach the real az, not the
wrapper), `approve_record` against a `python3` stand-in of the broker's approval page: it must post back every `printed` and every `profile_digest` field of a page that prints two records, and the same helper without either is refused 403; the file's own EXIT trap, run in a shell of its own under `set -euo pipefail` with a stand-in that is still running and one that has already exited: the shell must end with its own status, 0 or 1, must have stopped the stand-in, and must remove its work directory. It also runs `k47`'s readers (the kind, the broker's lines, the Admin API stand's and the exchange's records, the token search, the `--secrets-json` list and the two control edits) and `k8`'s copies on fixtures, each with a control the reader must catch, and holds the verdict to exit 3 for a run with an `UNKNOWN:` or `DEFERRED:` property or none judged.

The programs the checks drive are files, not text a run writes out. The three Go
clients are subcommands of `cmd/dev-proxy-stands`, the binary `dev-broker.sh`
builds and `dev-airlock.sh` runs: `probe-private` is `k4`'s private-address probe,
`probe-bound` is `k7`'s call to a bound host, and `load` is `k9`'s load driver and
the plain tunnel its baseline goes through. CI compiles and vets all three with the
rest of that command. The others are under `scripts/airlock/`: `k7-consumers.sh`
(the fixture and Google consumer boundary), `memscan.py`, `k6`'s boto3 steps
(`aws-boto3.py`), `k7`'s Slack poster (`slack.ts`) and `k7`'s git credential helper.

The grant's proxy password and placeholder stay out of a command's arguments, which
every process of the pod reads in `/proc/<pid>/cmdline`. `load` reads the proxy URL from
`--proxy-file` and the bearer from `--header-file`, and refuses `--proxy` and `--header`;
curl reads the proxy from a config (`-K`) and the header from standard input; and `k7`'s
git step reads the proxy from `GIT_CONFIG_*`. Each file is a `<(printf …)` path.

Where a check needs a secret the stack does not hold, the run extends the stack's own
memory store and makes every broker reread it. A control that needs other
profiles or another proxy setting — `k4`'s, which turns the refusal of a loopback address
off for one host — is a second broker process on the stack's own database, authority
and stand-ins with that one setting changed, and the step's `HTTPS_PROXY` pointed at
it. Every broker the run starts of its own — that control's, `k7`'s and the ones `k8`
expects to refuse to start — takes its environment from the running stack broker
(`/proc/<pid>/environ`) with the few variables it must change put in their place, so
none of them can be missing a setting `dev-airlock.sh` gave the stack's. `k7` goes
furthest with that device: its names are the consumers' own and its hosts are the real
services, so its broker has the stack's whole environment with its profiles file, its two
ports and its public URL changed, and both `AGENT_SECRETS_URL` and the grant's proxy
point at it. `k5`'s control is a second stack under `--keep-values`, `k6`'s a second
stack under `--no-kind`, and `k9`'s a second stack under `--idle-seconds 60`.

`k6` approves its own human-tier grant the way a person does: a pod session has no
operator, so the run signs in at the stack's issuer, which signs the approver in with
no page to fill, reads the request's page and posts the decision back with an `Origin`
header and each profile fingerprint the page printed, without which the broker refuses
the approval as one whose profile changed. `k9` runs each broker with `GOMAXPROCS=1`
by exporting it into the environment it starts the stack with, since `dev-airlock.sh`
has no option for it, and reads each
broker's CPU time from `utime` and `stime` in `/proc/<pid>/stat` and its peak memory
from `VmHWM` in `/proc/<pid>/status`, which is the quantity `getrusage` reports as
`ru_maxrss` for a process one can wait on — these two are `dev-airlock.sh`'s children,
not the check's.

It needs bash, curl, jq, go, python3, openssl, node and psql; `k2` and `k7` also need
`gh` (`k2`'s own step and the negative controls of `k2` and `k7` run the
`agent-secrets` of the pinned release before the airlock, `OLD_CLI_DEFAULT_TAG` in the
script, which `AIRLOCK_OLD_CLI_TAG` overrides, and `k7`'s consumer files come from
`sjawhar/dotfiles`), `k6` and `k7` need `bun`,
`wget`, `git`, `uv` and the clients `airlock-clients.sh` installs, `k9` needs `git`,
and `k15` needs `lake` from the Lean toolchain the environment names. Each bound host
listens on one loopback address and port 443, so only one stack runs on a machine at a
time.

## github-profile-check.sh

Runs the end-to-end checks of the broker's GitHub credentials on a local stack of its own: `p1`,
the profiles file served; `p2`, a GitHub profile's token asked for with its permissions cut to
what the installation holds; `p3`, a proxied profile's token kept in the proxy and sent only where
its kind allows; `p4`, a body carrying the removed `github_app` field refused
`GITHUB_APP_FIELD_REMOVED`; `p5`, a dotted App's access words served, its own name refused and a
target outside its accounts refused; and `p6`, the App's own token put only into a `GET` or a
`HEAD` under `/app`. It prints one `PASS` or `FAIL` line for each property they name, then
`all <n> assertions passed` when every one passed, so a reader tells a complete run from a
cut-off one.

```bash
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" packages/envoy/scripts/github-profile-check.sh
```

It starts `dev-broker.sh`, whose profiles file declares the kind `github` and the namespace
`demo`, names three of its uppercase `github-app` secrets, the two proxied profiles
(`DEMO_GITHUB_READ` and `DEMO_GITHUB_ADMIN_READ`) whose source is `DEMO_GITHUB_APP_PROXIED`, a copy
of `DEMO_GITHUB_APP` tagged `proxy=github`, and `github.demo.app`, the profile of the App's own
token of `github.demo`, a dotted App that serves its five access words with no profile of theirs.
It sets `DEV_BROKER_GITHUB_PERMISSIONS`, so the App's installations hold less than the profiles
and the words ask for, and `DEV_BROKER_PROXIED_GITHUB_IP`, so the stand-in GitHub is served over
TLS on port 443 of a loopback address (`GITHUB_PROFILE_CHECK_GITHUB_IP`, 127.0.0.9 unless set),
where the broker's proxy reaches it as `api.github.test`. It is the one driver that hands the
stand-in an installation map (`dev-airlock-stands --installation-permissions`). It enrols one pod
session of the service that owns the secrets, as the Legion daemon enrols a worker pod.

- `p1` reads the broker's `broker: profiles applied` line, runs `broker profiles check` on the
  stack's file with the store's tags (`--secrets-json`), which reports each profile and the
  namespace `demo` added, and adds an uppercase `github-app` secret no profile names to the store,
  which is refused `PROFILE_REFUSED` naming `github-app-by-name`.
- `p2` reads the token request the stand-in recorded, the broker's left-out lines and the values
  answer's `github_left_out`, drives an empty cut (`PROFILE_MINT_REFUSED`, no token request) and a
  token wider than asked (`MINT_FAILED`, given back).
- `p3` runs a child under each proxied profile: its value, sent straight to the stand-in, is
  refused; its read through the proxy reaches the stand-in with a minted token; a `POST`, which
  the `github` kind's `allow` does not hold, is refused by the proxy and reaches nothing; and the
  stand-in's deploy-key, organization-installations and commit-status routes answer by what the
  cut left in each token.
- `p4` posts a `github_app` body with `curl` to `POST /v1/requests` and
  `POST /v1/grants/{id}/values`.
- `p5` runs `github.demo.read --target acme-org`, whose token request the stand-in records with
  the `read` permissions cut; asks for `github.demo` by its own name, which is refused
  `PROFILE_REFUSED` naming `github-app-by-name` and the five words, `github.demo.push` among
  them, and runs nothing; and asks for `github.demo.push --target other-org`, which is refused
  `TARGET_REFUSED` with no token request to the stand-in.
- `p6` runs a child under `github.demo.app`, as `github.demo.app=DEMO_APP_TOKEN` since a dotted
  name is no shell name and gets no variable of its own: its `GET /app` through the proxy reaches the
  stand-in, which verifies the token as the App's own and answers 200, and its
  `POST /app/installations/<id>/access_tokens` is refused by the proxy, `403 APP_TOKEN_REFUSED`,
  so the stand-in is sent no such call.

No line it prints is a credential: a child prints the status of each call and no part
of any answer, a token read back from the stand-in is printed by its length, and a
refusal is printed as `agent-secrets` wrote it. Every line names the exit or HTTP status
it read. When the stack does not start, or the session cannot be enrolled, it prints one
`UNKNOWN` line saying which and exits 3, since no property was read. It exits 0 when
every property passed, 1 when one did not, and 2 on a usage error; `--keep-stack`
leaves the stack and the run's work directory up to look at a failure with, and
`--help` prints the usage.

Its negative control swaps the broker and drops the namespaces list (and `github.demo.app`) for
it: `DEV_BROKER_BROKER_BIN`, which it passes
to `dev-broker.sh`, names a broker binary that script starts in place of the one it
builds, and a broker built before dotted names fails `p5`, `p6` and the two lines of `p1` that
want the namespace and the reason `github-app-by-name`. Such a broker reads no `namespaces` list,
so the control sets `DEV_BROKER_PROFILES_WITHOUT_NAMESPACES=1` too, which `dev-broker.sh` takes to
write the profiles file without the list and without `github.demo.app`:
`DEV_BROKER_BROKER_BIN=<a broker built before dotted names>
DEV_BROKER_PROFILES_WITHOUT_NAMESPACES=1 scripts/github-profile-check.sh`. It needs bash, curl 7.84 or
later, jq, go and setsid, and a machine that
lets this user bind port 443 of a loopback address, as a Legion pod does; elsewhere the stand-in
cannot bind it and the run is `UNKNOWN`. It takes a few minutes once Go's build cache
holds the stack's binaries; on a cold cache it waits for `dev-broker.sh`'s six builds
under a bound of their own, up to 30 minutes. The stack runs in a session of its own and
is stopped as one process group, so a stop during the build ends that build with the
stack.

## project-secrets-check.sh

Shows on the local stack that a private Dispatch project's secret goes only to a
credential that names the project (R11 of dispatch://INFRA-3862). It starts one
`dev-stack.sh --project-access` run, makes `PRIV` private (owner carol, access list
bob), writes `PRIV_KEY` (tagged `dispatch-project=PRIV`, shared, agent tier, and `proxy=priv`, the kind the stack's profiles file declares) and
`PUB_KEY` (untagged), and drives six callers. For each it runs `agent-secrets request`
of the two secrets and one trade (`packages/cipher-client/scripts/print-trade.ts`,
which prints the token's `project_scope` and `projects` from the broker's
introspection), and prints one `PASS` or `FAIL` line per answer, naming the caller and
the secret. The last line is `project-secrets-check: <n> rows ran, <m> passed`; it
exits 0 only when all 16 rows ran and passed.

```bash
cd packages/envoy && LEGION_TEST_PG_DSN=... bash scripts/project-secrets-check.sh
```

| Caller | What passes |
| --- | --- |
| PRIV's pod (`legion-priv-worker`, mapped to PRIV for carol by its exchange entry) | its trade is `named` with `["PRIV"]`; after `agent-secrets enroll --pod --service legion-priv`, `PRIV_KEY` and `PUB_KEY` are granted |
| carol's session listing PRIV (`AGENT_SECRETS_PROJECTS=PRIV`) on the stack's machine, which no machine registration names | avenue F's refusal (`machine_not_registered` at the trade, `MACHINE_NOT_REGISTERED` at enrollment); before F's check exists, only a `person`-scope token with `["PRIV"]`, and both secrets granted. The line says which branch ran |
| alice's session listing PRIV | her trade is refused (her person cannot see PRIV) and her enrollment is refused `PROJECT_NOT_VISIBLE` |
| carol's session naming nothing | `PUB_KEY` granted, `PRIV_KEY` denied `project-not-named` |
| the machine's own session | its trade names no project, `PUB_KEY` granted, `PRIV_KEY` denied `project-not-named` |
| PRIV's pod behind the airlock | a request through the proxy that spends the `PRIV_KEY` placeholder is served by the bound host (the host's own answer is read); after carol is taken off PRIV and the broker's 30-second K3 cache has passed, the next request's `CONNECT` is refused 407 |

carol and alice each sign in with `agent-secrets login` on a box of their own (a HOME,
key directory, sign-in store and `agent-secrets-helper` each), at the stack's issuer.
Their sessions read no sign-in, so `agent-secrets register --exec` sends them to the
box's helper, which enrolls them under the person's sign-in with the projects the
session listed.

The negative control writes `PRIV_KEY` with no project tag; its `proxy` tag stays. Every caller then gets it,
and the run exits 1 with the line `control: the first caller that got PRIV_KEY although
it should have been refused: <caller>` (on the right stack, carol's session naming
nothing):

```bash
LEGION_TEST_PG_DSN=... bash scripts/project-secrets-check.sh --control untagged
```

Live mode runs the session half against a deployment and writes nothing:

```bash
bash scripts/project-secrets-check.sh --broker-url <broker> --secret <NAME>
```

Its environment names the pod's exchange token (`AGENT_SECRETS_MACHINE_TOKEN_FILE`),
the pod's enrolled key directory (`AGENT_SECRETS_KEY_DIR`), the operator's helper with
its machine login (`AGENT_SECRETS_HELPER_SOCK`), and an account token the broker lists
in `BROKER_API_ACCOUNTS` (`AGENT_SECRETS_ACCOUNT_TOKEN_FILE`), the only caller the
broker lets read a token's introspection. A missing one of the first three exits 2; a
missing account token fails the trade line as `UNKNOWN`. It runs the pod's trade (which
names the project), the pod's request for the secret, and the operator's session
listing that project, which reads F's check as the stack's row does. It takes no
Dispatch URL, since nothing of the session half reads one.

Until avenue A's `DISPATCH_ACCESS_ACCOUNTS` boot setting (t-a-5) and its private-project
switch (t-a-20) are on the branch under test, the run writes Dispatch's rows directly
in place of three of A's routes, reads them back, and says so on its output. The writes
are two functions, each named for the route it stands in for, so each body becomes that
call once the route answers: `standin_patch_access_private` for `PATCH
/api/v1/projects/PRIV/access {"visibility":"private"}` and `PUT
/api/v1/projects/PRIV/access/people/bob@example.com`, and, in the airlock row,
`standin_patch_access_owner` for `PATCH /api/v1/projects/PRIV/access
{"owner":"bob@example.com"}`. The rows need A's schema (`projects.owner`,
`projects.visibility`, `project_access`), so on a Dispatch without it the run stops
before any row with the route the write stands in for.

`scripts/project-secrets-check.test.sh` proves the driver's own decisions with fakes of
`dev-stack.sh`, `agent-secrets`, its helper, `bun`, `psql`, `curl`, `python3` and
`sleep`: each row passes on the right answer and fails naming its caller and secret on
a wrong one, the control fails, a run whose rows matched nothing fails, and live mode
refuses half its options. It needs bash and jq and takes a few seconds. The driver
needs what `dev-stack.sh` needs (Docker included, for the airlock's stands), `bun` with
this repository's packages installed, and a few minutes.

## callout-check.sh

Proves, on the whole local stack behind the NATS auth service, what the hub lets a
connection reach: `check c-callout-live` of the NATS auth service's verification.
`dev-stack.sh --callout` is that stack: natsd behind the auth callout, the service in two
brokers on one database, and the listener and Dispatch connecting as services with the
NATS-audience tokens the issuer writes them. All of what `--callout` adds is in
`lib/callout-stack.sh`, which `dev-stack.sh` sources on every run; without the option each
addition is empty. The check prints one line per property:
a session subscribes its own delivery channel; it is refused another session's, in
nats-server's own words (`Permissions Violation for Subscription to "..."`); a connection
with no credential is refused, and a token neither broker issued is refused (a stand-in token
endpoint plays the other broker), each in nats-server's own `Authorization Violation`, the only
answer `natsprobe` exits 4 for; the hub lists the listener's connection authorized as
`listener/<its machine id>`; and with one broker killed, three new sessions are each
admitted within 2 s, the first counted from the kill. A session opened before the hub has
read the killed broker's close can be routed to the dead replica and refused at the hub's
authorization timeout, so the check opens the first session once the hub lists one
`envoy-broker-callout` connection fewer (both brokers' connections carry that name, with the
broker's build after it when the binary names one), and says how long the drop took. The last
line is `all 6 assertions passed` (exit 0) or `<k> of 6 assertions failed` (exit 1); a probe that
reports nothing reads `UNKNOWN` and fails.

```bash
LEGION_TEST_PG_DSN=postgres://... bash scripts/callout-check.sh   # starts and stops its own stack
# or, in a shell that exported a `dev-stack.sh --callout` banner:
bash scripts/callout-check.sh
```

With nothing exported it starts `dev-stack.sh --callout` itself, passing on its own
arguments (`--database-url`, `--binaries`), and stops it on exit, which drops its
databases; against an exported stack it kills that stack's second broker, which the stack
outlives. Each probe is `natsprobe` (`cmd/natsprobe`), which tries any one subject by
hand too: as a session it trades the stack's pod token for a broker token, as a service
it presents `--service-token-file`, and `--no-credential` presents nothing.
`callout-check.test.sh` holds the verdicts to fakes, including the negative control:
`CALLOUT_CHECK_GRANT_ALL=1`, a service granting every session's channel, fails line 2, and
a hub that never drops the killed broker's connection fails line 6.

## backend-count.sh

Counts, for each test it names, the runs that passed on each store the registry holds: the
test's own subtest of each store (`onEachStore`, `cmd/cipher/store_rig_test.go`), so a store or
use change cannot pass on one store alone. The stores are the base names of the registry's files,
`internal/cipher/secretstore/backends/*.go` other than `backends.go` and the tests; a registry
with none prints `UNKNOWN: no registry file` and exits 1.

```bash
packages/envoy/scripts/backend-count.sh PACKAGE... -- TEST...
```

It runs only the named tests in only the named packages, `go test -json -count=1 -timeout 5m
-run '^(TEST|…)$' PACKAGE...`, each package a `./` path under `packages/envoy`, and prints
`TEST aws=N gcp=M memory=K` for each, then `go_test_exit=E`. It exits 1 when no package or no
test is named, when a package is not a `./` path, when a name is not a Go test name, when a named
test has no passing run on some store (a test in none of the named packages included), or when go
test failed. It counts only the tests it names, so another test's store subtests cannot stand in
for a new test's.
`GO_TEST_SKIP` is go test's `-skip` pattern: the negative control
`GO_TEST_SKIP='^(TestA|TestB)$/^memory$'` makes both lines read `memory=0` and the run exit 1.
`backend-count.test.sh` holds it to that behind a stub `go` on `PATH`, which `envoy-go-checks`
runs as "Count test for backend-count.sh": a named test with no memory pass fails naming memory,
and a registry directory with no store file (`BACKEND_COUNT_REGISTRY`) is `UNKNOWN`.
`GO_TEST_TIMEOUT` replaces the 5-minute `-timeout` for a run of its own.
In `ci.yaml`, `envoy-go-skips` runs the reached store-form test targets (`cipher_backend_count_test` and `api_backend_count_test`) through `.github/actions/bazel-test`, converts their `test.log` files with `go tool test2json`, and passes the stream to `backend-count.sh --report` in "Count the store-form rows on each backend".
For unit-test execution and skip accounting, see [What the unit step counts and skips](../../../.github/ci-notes/ci-job-envoy-go.md#what-the-unit-step-counts-and-skips).
On CI a standalone test run also keeps its report in `$RUNNER_TEMP/go-test-events/backend-count-*.jsonl`, one file per run for the job's artifact.
Locally it deletes the temporary report on exit; `--report` writes no events file.

## database-skips.sh

The one skip counter of the module's database-backed packages: it runs `go test -json` and
counts the tests that skipped, and fails on any. A database suite skips, which go test counts
as a pass and prints nothing for without `-v`, when its variable is unset, and a `t.Skip`
left in one skips it with the variable set.

```bash
BROKER_TEST_DATABASE_URL=postgres://… packages/envoy/scripts/database-skips.sh
DISPATCH_TEST_DATABASE_URL=postgres://… BROKER_TEST_DATABASE_URL=postgres://… \
  packages/envoy/scripts/database-skips.sh --var DISPATCH_TEST_DATABASE_URL \
  --var BROKER_TEST_DATABASE_URL --race --timeout 70m ./internal/dispatch/api/
packages/envoy/scripts/database-skips.sh --report REPORT.json [-run=PATTERN] [-skip=PATTERN] [PACKAGE...]
```

A `PACKAGE` is a pattern under `packages/envoy`, `./dir/` or `./dir/...`. With none it runs
its default table, `./internal/cipher/...`, `./cmd/cipherd/` and `./internal/holdrecord/`, less
the packages its `DEFAULT_EXCEPT` takes out of them (it is empty: a race-lane package under the
broker's tree that opens no database would be excluded there). That is one `go test -json -count=1 -timeout 15m` from `packages/envoy`, then it
reads that report. `--var NAME` names a variable the packages need, and repeats; with none it is
`BROKER_TEST_DATABASE_URL`. A named variable that is unset or empty prints
`database_skips=UNKNOWN` naming it, and nothing runs.
`--race` adds `-race`, and `--timeout D` replaces the `-timeout`, as `GO_TEST_TIMEOUT` does
when `--timeout` is not given; it bounds each package's test binary and not the run, since
the packages run several at a time, so one that starts late ends later. `--skip PATTERN` adds
go test's `-skip`; go test reports nothing for a test it leaves out, so that test is neither
run nor counted as a skip. `--count-table` runs every `PACKAGE` and counts the skips of the
default table's packages among them alone; the others' skips are not counted and they are not
held to showing a run, but a failure of theirs fails go test and so the count. A run whose
packages hold none of the table's prints `database_skips=NONE`, not a zero, and passes or fails
on go test's result. `--report` reads a `go test -json` report instead and runs nothing, and
refuses the five options that shape a run of its own (`--var`, `--race`, `--timeout`, `--skip`,
`--count-table`). Beside it, `-run=PATTERN` and `-skip=PATTERN` say which tests the run that
wrote the report took, as a Bazel target's `-test.run` and `-test.skip` do, each in one shape
only, `^(Name|Name|…)$`, each alternative a whole test name: `Test`, `Fuzz` or `Example`, then no
whitespace and no regex metacharacter, the rule the test groups list tests by. Any other shape
(`^(.*)$`, `^(A)|(B)$`, a bare name) is refused as a usage error. An `EXPECTED_SKIPS` line whose
test the pattern leaves out is not held, and every other line is, a line whose test the package
no longer has among them, which reads UNKNOWN in the report whose pattern takes it. Both are
refused without `--report`.
On CI each test run also keeps an exact copy of its report in
`$RUNNER_TEMP/go-test-events/database-skips-*.jsonl` for the job's artifact. Locally the
temporary report is deleted on exit. `--report` writes no events file.

It names the packages as `go list` does under the run's own flags, so a pattern spelled
`./cmd/./cipherd/` counts the package it runs. It prints `SKIP PACKAGE TEST` for each skip of a
listed package, then `database_skips=N` and, for a run of its own, `go_test_exit=E`. The tests
`EXPECTED_SKIPS` names in the script skip by their own design in every CI run, which sets the
database variables and none of what those tests need (a corpus, a seeded database, a built
Lean model, the timing lane's `DISPATCH_BENCH_TIMING`), and are not counted; each line gives
its reason, and a line without one
is refused. A report that is missing or empty, one in which a listed package with test files
holds no test that passed or failed (its tests all skipped, or its `TestMain` returned before
it ran them), and an `EXPECTED_SKIPS` line whose package is listed but whose test the report
does not hold, print `database_skips=UNKNOWN`, name what could not be read, and exit 1. A
failed test fails the count, read from a report as in a run. It exits 0 only when tests ran,
none skipped but the expected ones, none failed, and go test passed. A failure prints, on
stderr, each failed test, each test a failed package never finished, that package's output
from its first `panic: ` on, that of its tests that did not pass, and any line test2json files
under a test after that test's own `--- PASS` or `--- SKIP` (a timed-out binary's goroutine
dump and a data race report among them), the build output and, for a run of its own, go test's
stderr. A run of its own also prints each package's `pass|fail PACKAGE <seconds>s` on stderr.

For unit-test execution and skip accounting, see [What the unit step counts and skips](../../../.github/ci-notes/ci-job-envoy-go.md#what-the-unit-step-counts-and-skips).
The other units keep their Bazel execution.
`database-skips.test.sh` holds it to eight controls, which `envoy-go-skips` runs as
`//packages/envoy/scripts:database_skips_test`: a skip planted through a Go overlay in `./internal/cipher/api/`,
`./cmd/cipherd/` and `./internal/dispatch/api/` is counted; either variable unset or empty is
UNKNOWN; a report that shows no run (no test ran, only expected skips ran, or one package ran
none) is UNKNOWN, a failed test fails, a race report filed under a passed subtest is printed, and
a skip in a package spelled other than canonically is counted;
`--timeout 1s` ends a package's binary; a copy with
one `EXPECTED_SKIPS` line deleted, in a temporary checkout, counts that test's skip; with
`--count-table` a skip planted in a package outside the table is not counted, one planted in the
table's package among them is, a failure planted outside the table fails the count, and a run
with no package of the table prints `database_skips=NONE`; and beside `--report`, `-run=` and
`-skip=` leave the lines of the tests they leave out unheld, hold the rest, a line for a test the
report lacks reading UNKNOWN, still count a skip outside the table, refuse four shapes that are
no list of whole names and take a name with a non-ASCII letter, and each is refused without
`--report`; and `database-skips-targets.py`, over test logs laid out as the legs upload them and a
stand-in Bazel answering each target's args, passes when each target's report holds its own
expected skips, reading `-test.run` and `-test.skip` as two words or as `flag=value`, and fails,
still counting the other targets, when one target's report lacks an expected skip its `-test.run`
takes or one target's query fails, and on a directory with no `test.log` of the package. The
eighth holds the test's own output: a
control that passes prints no line that a reader or a grep of the CI log takes for a test failure
(`--- FAIL:`, a `FAIL` or `UNFINISHED` line, a panic, a race report), since its planted tests'
output is printed only beside a control that failed; and each test the script plants is named
`TestPlanted…`, which it checks against every failed or unfinished test its controls' runs
printed, so a grep tells a planted failure from a real one. It needs a scratch Postgres named by
both `BROKER_TEST_DATABASE_URL` and `DISPATCH_TEST_DATABASE_URL`.

## forced-order.sh

Runs the forced-order tests of each package named, every `TestForcedOrder…` test, on a
nats-server whose own code carries hold points: places where a test parks the server's goroutine
(`internal/testnats/hooks.go`, `testnats.Hook`) to force an order its scheduling would only
sometimes produce — a consumer's state write held while a consumer of the same name is deleted
and created again, a JetStream API request held while its server shuts down, released before
`Stop` returns, a committed stream entry held before one server stores it.

```bash
packages/envoy/scripts/forced-order.sh ./internal/testnats/hooktest/
packages/envoy/scripts/forced-order.sh -server 2.15.3 ./internal/testnats/hooktest/
packages/envoy/scripts/forced-order.sh -server 2.10.29 ./internal/testnats/hooktest/
packages/envoy/scripts/forced-order.sh -C packages/daemon ./internal/testnats/
packages/envoy/scripts/forced-order.sh -C packages/daemon -server 2.15.3 ./internal/testnats/
packages/envoy/scripts/forced-order.sh -drop write.preIO ./internal/testnats/hooktest/
packages/envoy/scripts/forced-order.sh -timeout 25m ./internal/bus/
```

It copies nats-server's module at the version it runs out of the module cache, applies
`internal/testnats/testdata/hooked/v<version>/server.patch` to the copy, and adds the shared
`testdata/hooked/zz_measure.go` (the event, the hook and the reporting helpers) and that version's
`zz_measure_write.go` (its consumer state writer, and on 2.15.1 and 2.15.3 the duplicate-window
hooks, which read that version's own fields). It then runs
`go test -tags odatrace -race -v -run '^TestForcedOrder'` with
nats-server replaced by the copy: for a module of the workspace, in a copy of `go.work` with
absolute `use` paths, so every other module version is the one CI's own build links, except a
module the hooked version requires at a later release (2.10.29 adds `go.uber.org/automaxprocs`;
2.15.3 raises `antithesis-sdk-go`, `klauspost/compress`, `nats-io/jwt` and `nats-io/nkeys`
to the releases its `go.mod` requires); for a module with no workspace, on a copy of the
module's `go.mod`. A workspace that does not use the module, or that replaces a module with a
directory, is refused.
Replacements whose targets are module versions remain in the copied workspace.
A module whose `go.mod` replaces nats-server is refused because the hooked copy would take
the replacement's place. It reads go's JSON with `jq`. Nothing else of nats-server
changes, the repository's own files are never written, and no other build sees a hook.
The hold points are `write.preIO`, `write.preRename` (2.15.1 and 2.15.3: 2.10.29 writes `o.dat` in
place), `flush.encoded`, `store.create`, `api.worker`, `client.publish`, `meta.apply`,
`stream.apply`, and `dedupe.reset` and `dedupe.purged` (2.15.1 and 2.15.3: a stream update past its
re-arm of the purge of remembered duplicate ids and before it stores the new window, and a purge
that has done its work with the dedupe lock held; 2.10.29's purge takes the lock its update holds
across both steps, so no purge runs between them there);
`hooks.go` says where each one is. A server's shutdown, and its lame duck, report `server.shutdown`
before they stop anything and `server.down` once the shutdown has waited for its goroutines: the
hook releases every hold on that server at the first and parks none of its goroutines until the
second, so a `Stop` or a `LameDuck` with an operation held returns, and the held operation lands
or fails. 2.15.1's lame duck stops JetStream before it calls `Shutdown`; 2.15.3's closes its
clients first and leaves JetStream to `Shutdown`; on both the report comes as the lame duck
begins, before it moves its Raft leaders.

`-C` names the module, relative to the caller's directory, as `go -C` does (`packages/envoy` by
default), and the packages are relative to it; an empty `-C` is refused. `-server` is the
nats-server version, by default the one the build links; 2.15.1 (the VM hub's), 2.15.3 (the
clustered hub's) and 2.10.29 are hooked, and any other version is refused, so a module
that moves to a new nats-server fails here until its hooks are ported; an empty value
is refused too. `-drop <point>` removes the hook calls that pass that point, exactly,
before the build, which is each test's control: a test holding at a dropped point fails
waiting for its hold, and with `-drop server.shutdown` the test that stops a held server
fails at its own deadline, since the stop then waits for the parked goroutine. A name no hook of
that version reports is refused before anything is built, so a mistyped point cannot fail a test
on a compile error. It fails, naming the package, when a package declares no `TestForcedOrder`
test, or runs none because every one skipped. The script reads each package's verdict from its own
events and replaces a skip-only package's `ok` with `FAIL`.

`-timeout <duration>` sets go test's timeout and takes precedence over `GO_TEST_TIMEOUT`.
An empty flag value is refused.
Without the flag, `GO_TEST_TIMEOUT` sets the timeout, defaulting to `10m` if unset or empty.
`forced-order.test.sh` checks eleven cases: seven refusals (a package whose tests all skip, an unknown `-drop` point, an empty `-server`, an empty `-timeout`, an empty `-C`, a module that replaces nats-server, and a workspace whose `go.work` replaces a module with a directory), verbose test output with no gotestsum summary, two passing packages with interleaved events, a skip-only package whose `ok` event follows another package's output chunk with no newline, and a failing package whose `--- FAIL` event follows another package's output chunk with no newline.
`ci.yaml`'s `envoy-go-race` job runs that test and three forced-order targets.
The refusal harness, linked-server target and v2.15.3 target can run concurrently; the exclusive v2.10.29 target runs alone after them.
The linked-server target names no `-server`, so it hooks the version the workspace links and runs `./internal/testnats/hooktest/`, `./internal/bus/`, `./consumernames/`, `./cmd/listener/`, `./internal/dispatch/legion/` and `./internal/topology/`.
The Legion package's two regressions hold `stream.signal` to check that the intake rig's `quiet` and `judgedOrWaiting` wait for an acknowledged message that the durable has not counted.
They run on the linked server alone and need the job's Postgres service and `DISPATCH_TEST_DATABASE_URL`.
The topology row runs `TestForcedOrderTheRemakeSendsAgainTheConsumerReadNoMemberAnswers` and `TestForcedOrderTheRemakeConfirmsAnUnansweredDelete` on the linked server alone; both hold `meta.apply`.
It needs no Postgres service.
The v2.15.3 target runs hooktest, `./internal/bus/`, `./consumernames/` and listener; listener's row holds `dedupe.reset`.
Both targets give `-timeout 12m`, since every row of `internal/bus` and `consumernames` runs on one copy, an R1 cluster and R3.
The v2.10.29 target runs hooktest and `./consumernames/` alone: the session consumers and the listener refuse 2.10.29, which also has no `dedupe.reset`, so their rows would all skip there and leave a package whose every forced-order test skipped.
Its `daemon-go` job runs the script with `-C packages/daemon`, with no `-server` and with `-server 2.15.3`; the daemon refuses 2.10.29 (`natsversion.Refusal`).
When `go.mod` moves to a nats-server with no hooks, both unversioned runs fail until the hooks are ported.
The v2.10.29 target keeps the 10-minute deadline; the Envoy job also caps each complete target at 900 seconds and the job at 45 minutes.
`.github/ci-notes/ci-job-envoy-go-race.md` explains the execution inputs, service and budget.

The log shows Go's verbose output. Only `go test -json` stdout goes into the events file.
CI keeps the events in `$RUNNER_TEMP/go-test-events/forced-order-*.jsonl`. A local run deletes
the temporary events file on exit.

## store-live-check.sh

Runs one secret store's live contract tests against that store's real service and counts
what they did, so a live run that ran nothing cannot read as a pass. Run it from
`packages/envoy`, where its `go test` finds the store's package:

```bash
BROKER_GCP_LIVE_PROJECT=<project number> BROKER_GCP_LIVE_KMS_KEY=<key name> \
  scripts/store-live-check.sh gcp
BROKER_ONEPASSWORD_LIVE_VAULT=<test vault id> OP_SERVICE_ACCOUNT_TOKEN=<read-write token> \
  OP_SERVICE_ACCOUNT_TOKEN_READONLY=<read-only token> scripts/store-live-check.sh onepassword
```

The store is named by its registry id. Two stores have live tests. `gcp`
(`go test -tags gcplive -run Live ./internal/cipher/secretstore/gcp/`) runs
`TestGCPLiveRunsTheStoreContract` and `TestGCPLiveRunsTheWriterContract`, which make each contract
case's secrets under a random `broker-live-<hex>-` prefix of that project and delete them when
the case ends. The writer contract signs in from the environment, as `agent-secrets` does, and
arms its lost answers and refusals between the writer and the wire. `onepassword`
(`go test -tags onepasswordlive -run Live ./internal/cipher/secretstore/onepassword/`) runs
`TestOnePasswordLiveRunsTheStoreContract` and `TestOnePasswordLiveRunsTheWriterContract` against
the vault `BROKER_ONEPASSWORD_LIVE_VAULT` names, under a random `cipher-live-<hex>-` title prefix,
beside its read-only token's denial and its two concurrent-write cases. The tests refuse the
vault named `Agent`, by name or by id, and the `op` case needs `op` on `PATH`. Each store's run
gets a `go test -timeout` of its own: `gcp` 10 minutes, `go test`'s default, and `onepassword`
30 minutes. Its store contract waits out the store's read lag, and a run against the test vault
took 907 s, so the default would cut it off as a failure.

It prints `passed=N skipped=M failed=K`, each skipped or failed test's name, how many cases
of each of the store's two live contracts passed, and where the event stream is kept
(`STORE_LIVE_CHECK_EVENTS`, else a file of its own). It exits 0 only when N is above zero, M
and K are both zero, and each live contract (`TestGCPLiveRunsTheStoreContract` and
`TestGCPLiveRunsTheWriterContract` for `gcp`, `TestOnePasswordLiveRunsTheStoreContract` and
`TestOnePasswordLiveRunsTheWriterContract` for `onepassword`) passed with its store's level and at least one
case, so a run of some other live test alone, or of one contract alone, a contract renamed or
deleted, is no pass. A skip counts as a failure because a
live test skips when its variables are unset, which is the shape a live run fails in: the
tests pass, nothing ran, and the run looks green. A run that wrote no event at all prints
`UNKNOWN: go test wrote no events` and exits 1, so an empty set is never read as a pass, and
a run whose store variables are unset is refused by name before go test runs.
`store-live-check.test.sh` holds it to its rows behind a stub `go` on `PATH`, which
`envoy-go-checks` runs as "Isolation test for store-live-check.sh": a run whose tests all
passed, with each contract's cases counted and its events kept, also with no events path set;
one of another live test alone; one of the read contract alone; one of the contract with no
case; one with a skip; one with a failed case; one that wrote no event; one with the store's
variables unset; one naming no store; one naming a store with no live tests; and the
`onepassword` row's own: a run of both its contracts, which also reads that the stub `go` was
given `-timeout 30m`, one of its read contract alone, one whose live tests skipped, and one with
its three variables unset.

## AWS read stand for process checks

`internal/cipher/secretstore/aws/awstest.NewReadStand(local)` serves an `awstest.Local` through a real loopback HTTP listener on an OS-selected port.
It answers the AWS SDK's `ListSecrets`, `DescribeSecret` and `GetSecretValue` JSON requests; it contains no broker policy or production test route.
A Go process driver owns the stand, mutates the provider with `Local.Put` and `Local.Delete`, and calls `stand.Close()` on every exit.
Two stands can share one `Local` while keeping separate gates and event sequences, so each broker has an attributable endpoint.

Set the child broker's `AWS_ENDPOINT_URL_SECRETS_MANAGER` to `stand.URL()` (the underscore between `SECRETS` and `MANAGER` is required).
Use an isolated process environment, synthetic `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, `AWS_REGION=us-east-1`, empty AWS config/credentials files, and disabled instance metadata.
The existing production store settings are `BROKER_SECRETS_STORE=aws-secrets-manager`, `BROKER_SECRETS_PREFIX=example/agent-secrets/`, and `BROKER_SECRETS_KMS_KEY_ARN=awstest.KeyARN` (the constant's value, not its Go name).
Seed each fixture with that same key ARN to avoid a KMS alias lookup; this stand does not serve KMS or STS.
`awstest.SignInOnly` and `awstest/stand_test.go::standRig` show the SDK-test environment isolation and actual `Backend.ParseConfig`/`OpenStore` wiring.

`stand.Arm(awstest.ListSecrets, "example/agent-secrets/")` holds the next list with exactly that name-filter prefix.
`stand.Arm(awstest.DescribeSecret, name)` holds the next describe with exactly that `SecretId`; `stand.Arm(awstest.GetSecretValue, awstest.ARN(name))` holds that ARN's next value read.
Names and ARNs are distinct gate targets, and an empty list target means an unfiltered list.
Each arm returns a one-shot `ReadGate`; gates for the same operation and target are claimed in arm order.
After starting the operation, `gate.WaitEntered(ctx)` returns its sequence and acknowledges that its complete success or error response bytes were captured before the wait.
Mutate `Local` only through its methods, not through maps or date pointers already given to it.
Later requests can overtake the gate and see the new provider state; `gate.Release()` sends the frozen answer without another provider read.
Release is idempotent and disarms a gate that has not been claimed.
`gate.Done()` closes after the handler finishes, or when an unused gate is disarmed.
Cancellation and stand shutdown end a gate wait, and `Close` waits for admitted handlers.

`stand.Events()` returns an ordered copy of arrival, frozen-entry, release and handler-completion records with operation, target and request sequence, but no values, headers or complete request bodies.
A handler's written completion does not prove that its SDK client or broker consumed the answer.
For a process proof, require the real authenticated reread's complete HTTP 200 before releasing the obsolete answer; an unsigned 202 is only acceptance.
The four named `TestReadStand…` tests in `awstest/stand_test.go` drive the real SDK and store adapter over this listener.
They prove neither cipherd process reachability nor its five-minute ticker, authenticated HTTP completion, publication controls or any other process-proof result.

The stand is for synthetic development/test data only: no IAM or signature verification, writes, explicit versions, pagination, filters other than one name prefix, binary values, KMS or STS.
Provider versions and deletion behavior are Local's; value responses carry Local's name, ARN and string, not additional version/timestamp fields.
The reused loopback service privately retains read request bodies until the stand is discarded; its saved headers are cleared, and that recorder is not exposed.
Events are retained without truncation for the stand's lifetime.

## Actual-process reread driver

`cmd/cipherd/reread_process_test.go::TestCipherdRereadProcess` is an opt-in `rereadprocess` build.
It starts the supplied actual broker through `dev-broker.sh`, with one disposable database per stage on the real PostgreSQL server `DEV_BROKER_POSTGRES_URL` names.
That server must hold only disposable test data and allow database creation.
The parent run starts and stops the server; this driver creates and drops only its own databases.
Its Go startup reader uses `internal/cipher/ciphertest.RigBannerExports` and the actual `lib/rig-banner.sh` decoder, waiting for the complete banner and refusing duplicate opening lines.
Only that block's supported export words are decoded; outside lines and unsupported values are not used, and no log text is evaluated.
Every listener this driver or its harness starts binds an OS-selected port.
No mode changes the broker's five-minute policy interval, its authority rules or an HTTP API.
The process/ticker/control runs belong in an external builds Job, not an issue pod.

### Build and run

All paths are absolute.
`REREAD_SOURCE_ROOT` is the candidate checkout, with its Git metadata and complete module inputs.
`BASELINE_SHA` names the comparison commit that checkout holds, through `internal/testbaseline.Commit`; it is not inferred from a branch.
`TMPDIR`, `HOME`, `GOCACHE`, `GOMODCACHE` and `GOTMPDIR` belong to the external run's scratch disk.
The build needs Go 1.27.3; the runtime needs Linux `/proc`, Bash, jq, curl and psql, with no Docker or cloud credential.
`REREAD_CAPTURE` is a new directory for each invocation: an existing `evidence.jsonl` is refused.
`REREAD_LABEL` must be `head`, `writer-lock` or `obsolete-metadata`.
An inherited `ENVOY_TEST_GO_OVERLAY` is refused.

From the candidate's `packages/envoy`, after setting those inputs:

```bash
go test -tags=rereadprocess -c -o "$TMPDIR/cipherd-reread-driver.test" ./cmd/cipherd || exit "$?"
DRIVER="$TMPDIR/cipherd-reread-driver.test"
REREAD_ACTION=build REREAD_LABEL=head REREAD_CAPTURE="$OUT/head-build" \
  "$DRIVER" -test.run '^TestCipherdRereadProcess$' -test.v -test.timeout=30m || exit "$?"
code=0
REREAD_ACTION=run REREAD_LABEL=head REREAD_INPUTS="$OUT/head-build/inputs" \
  REREAD_CAPTURE="$OUT/head" \
  "$DRIVER" -test.run '^TestCipherdRereadProcess$' -test.v -test.timeout=45m || code=$?
printf '%s\n' "$code" >"$OUT/head/test-exit-code"
test "$code" -eq 0 || exit 1
```

`OUT` is an absolute scratch output directory.
Export `REREAD_SOURCE_ROOT`, `BASELINE_SHA` and `DEV_BROKER_POSTGRES_URL` before those commands; never pass a database password as a command argument.
Build mode performs no process proof.
It uses `cmdtest.BuildCommand` once per program and copies the six executables into `inputs/bin`, retaining `inputs/manifest.json`.
The six names are `broker`, `dev-oidc-issuer`, `dev-airlock-stands`, `agent-secrets`, `agent-secrets-helper` and `agent-secrets-devrelay`.
The manifest records label, source root, actual HEAD, baseline, complete candidate and effective source-tree SHA-256 values, every source-file digest, driver digest, build flags and every binary's SHA-256 and Go build settings.
Build mode generates its own private `inputs/overlay.json`; only the control's retained `policy/current.go` may replace a candidate file.
It passes that overlay explicitly to `cmdtest.BuildCommand`, never edits the product tree, and copies executables with `programfile.Write` and its fork-lock guard.
Run mode requires absolute `REREAD_INPUTS` and verifies the source, HEAD, baseline, label, driver and binary identities against the manifest.
It never builds a missing executable.
The source checkout and retained inputs must remain at their recorded absolute paths; rebuild the inputs after moving the candidate.
A failed build or start is unknown evidence, not a passing row or a caught control.

`DEV_BROKER_BINARIES` is the harness's prebuilt-directory input, matching `dev-stack.sh`'s complete-directory contract.
`DEV_BROKER_BROKER_BIN` still overrides just the broker.
Neither input changes memory or GCP store selection.
`DEV_BROKER_AWS_STAND_URL` selects only the synthetic AWS read stand, is mutually exclusive with the GCP and 1Password inputs, and requires `http://127.0.0.1:<nonzero port>`.
The harness uses the existing non-memory API front and clears the same forbidden airlock test settings as its GCP mode.
Only the broker child receives synthetic AWS identity, empty config/credentials files, disabled IMDS and loopback Secrets Manager/KMS/STS endpoints.
Its real SDK endpoint setting is `AWS_ENDPOINT_URL_SECRETS_MANAGER`.
The driver checks the child command, executable digest, environment, health and public store settings.

### Assertions and capture

The driver runs three stages: `list`, `describe` and `value`.
Each stage first proves actual cipherd SDK transport reachability for ListSecrets, DescribeSecret and GetSecretValue.
It enrolls a session through the existing local issuer and `dev-airlock-stands enroll-pod`, then uses the same complete-response signing helper as `brokerProcess.sessionReread`.
It reuses `lib/check-stack.sh`'s complete-JSON broker-log reader and the harness's `lib/exec-env.sh` child isolation.
No session row or policy state is injected into PostgreSQL.

All three stages cover newer served, absent and refused answers.
The recent-Describe stage changes and observes the cached boot answer before arming each Describe gate, establishing a genuine changed-answer anchor under AWS's nonzero five-minute `ListLag`.
The value stage also covers both directions of a type change at the same value version: an obsolete malformed decode must not refuse a now-valid type, and an obsolete successful decode must not clear the new type's refusal.
Other value rows change the value version and retain valid, deleted and malformed-value answers.
Metadata refusals must keep `tier-tag-malformed`; value refusals must keep `value-malformed`.

For each retained provider answer, `http-before-release` needs the session's complete HTTP 200, full body read and exact `name`, `served`, `reason` and `type` before release.
An unsigned 202 is never completion.
The observation guard is one tenth of the real reread route's `wire.ReleaseDeadline`, currently 2.5 seconds.
It bounds waiting for a lock control, not a new production latency promise.
The original HTTP requests stay alive after that guard, so a lock control must still complete every authenticated call after release.
At most five sequential guards spend half the real 25-second route bound.
All listing-stage calls start before its shared gate opens.

`obsolete-http-completed` records the exact frozen request's successful provider completion.
That alone is not broker completion.
The driver holds the next real scheduled ListSecrets entry before observing retention.
`cmd/cipherd/main.go::policyRefresh` is five minutes; `loadFirstPolicy` constructs `policy.NewCurrent` with it.
`policy/current.go::NewCurrentOn` calls `Refresh` synchronously, including `readValues`, before `ticks.Next` permits the next tick.
The only other command-source full refresh is boot's catch-up before bind (`main.go`'s `bootConfig.Catchup`).
There is no leased-loader scheduled entry in this consumed command/policy source.
These source paths and their digests are part of the capture; a changed scheduler requires a new applicability review.
A failed scheduled refresh is unjudged, not successful obsolete-publication proof.
There is no sleep in place of this completion barrier.

The retained observation performs no POST reread.
`api/handlers_secrets.go::readSettings` reads `Machine.Policy.Get().Secrets` and `JudgeSeconds` for `GET /v1/settings`'s `judge_keys`.
Every fixture has a judge tag, so that cached field proves served state and retains a changed guidance marker.
`policy/metrics.go::NewUnservableSecrets` reads `Current.Get().Refused` on a metrics scrape.
An absent fixture must occur in neither surface; a refused one must carry its exact refusal reason and not be served.
The driver also requires no provider event during these two reads, while the next full listing remains blocked, so neither surface can repair an obsolete publication.

`evidence.jsonl` contains 72 required structured rows: the existing 71 observations plus `cleanup`, followed by one terminal `summary`.
Each observation row has label, action, name, verdict, causal order, timestamp and safe observations.
HTTP captures retain status, content type, complete-body byte count/SHA-256 and the reread response's four metadata fields, never secret values or credentials.
The three `<stage>-provider.json` files contain only ReadStand's value-free provider events.
Do not upload the harness's temporary work directory, process logs, key material or issuer token files.
The driver's test cleanup stops only its owned process groups, waits for their exits and requires `dev-broker.sh`'s database-drop confirmation for all three stages.
An unexpected early exit, SIGKILL escalation, missing database-drop marker or output write failure is `UNKNOWN`.
A provider gate's completion is never evidence that PostgreSQL was disposed of.
The terminal summary runs after process, database, provider-output and temporary-directory cleanup.

On a terminal write, sync or close error, the driver renames `evidence.jsonl` to `evidence.jsonl.incomplete`.
If the rename fails, it tries to remove the file.
If both operations fail, the driver panics and exits `2`.
The file may still hold a complete passing head or caught-control summary.
Reject that file regardless of its summary.
Head acceptance requires raw driver exit `0`.
A caught control requires raw exit `1`.
Record the raw driver's exit status, not a wrapper's collapsed failure status.
Never consume the incomplete file as a process result.

`TestRereadEvidenceRejectsUninvalidatableTerminal` drives the real evidence writer in child test processes.
It covers the passing head and both exact control failure sets:

- Normal runs retain complete 73-row records with raw exit `0` for head and `1` for caught controls.
- A terminal write failure leaves no `evidence.jsonl` and a summary-free 72-row `evidence.jsonl.incomplete`.
- A close error with refused rename and remove operations leaves a complete readable candidate, but raw exit `2` prevents acceptance.

Run the test alone from the candidate's `packages/envoy`:

```sh
GOMAXPROCS=2 GOFLAGS=-p=2 go test -tags=rereadprocess ./cmd/cipherd -run '^TestRereadEvidenceRejectsUninvalidatableTerminal$' -count=1 -v -timeout=5m
```

This test does not prove a full process, ticker or control result.

`PASS` means that row observed its fact; `FAIL` means its assertion failed; `UNKNOWN` means a prerequisite or completion could not be judged.
Missing rows become `UNKNOWN`, and a package-only pass or a skipped root is no result.
The test executable exits nonzero for either failed or unknown evidence, including a caught control.
The terminal summary lists `required`, `failed`, `unknown`, `control` and `cleanup_finished`; its verdict and the externally recorded native test exit must agree.
An unrelated native test or cleanup failure makes the summary `UNKNOWN`, even if the expected control assertions also failed.
Run all three stages: selecting only a subtest leaves the other required rows unknown.

### Exact-candidate causal controls

Build mode retains each control only under that invocation's private `inputs/mutation/current.go`, with `inputs/mutation/identity.json`, `inputs/overlay.json` and `inputs/manifest.json`.
Each source anchor must match exactly once in the actual candidate.
There is no fixed old whole-file hash, external control generator or separate scratch judge.
Control inputs belong in the proving run's private scratch directory, never in the product tree.
The same already-compiled driver builds and runs each control:

```bash
for label in writer-lock obsolete-metadata; do
  REREAD_ACTION=build REREAD_LABEL="$label" REREAD_CAPTURE="$OUT/$label-build" \
    "$DRIVER" -test.run '^TestCipherdRereadProcess$' -test.v -test.timeout=30m || exit "$?"
  code=0
  REREAD_ACTION=run REREAD_LABEL="$label" REREAD_INPUTS="$OUT/$label-build/inputs" \
    REREAD_HEAD_CAPTURE="$OUT/head" REREAD_CAPTURE="$OUT/$label" \
    "$DRIVER" -test.run '^TestCipherdRereadProcess$' -test.v -test.timeout=45m || code=$?
  printf '%s\n' "$code" >"$OUT/$label/test-exit-code"
  test "$code" -eq 1 || exit 1
  jq -e -s 'length == 73
    and ([.[].row] | unique | length == 73)
    and (.[-1] | .row == "summary" and .verdict == "FAIL"
      and .control == "CAUGHT" and .unknown == [] and .cleanup_finished)' \
    "$OUT/$label/evidence.jsonl" || exit 1
done
```

`REREAD_HEAD_CAPTURE` must be absolute and contain all 72 passing head rows, its passing terminal summary and the externally recorded zero `test-exit-code`.
The control run requires identical driver bytes, source candidate, source root, baseline and HEAD, plus different broker bytes.
It verifies the exact expected `must_fail` and `must_pass` lists retained in each manifest.

| Label | Private mutation | Exact required failures; every other required row must pass |
| --- | --- | --- |
| `writer-lock` | Add `sync.Mutex` to `Current` and acquire that one writer mutex in both `Refresh` and `RefreshOne`, across all provider I/O. | Only `http-before-release` for `SERVED`, `ABSENT` and `REFUSED` in `list`, `describe` and `value`, plus `TYPE_SERVED` and `TYPE_REFUSED` in `value` (11 rows). Original complete HTTP responses, obsolete-work barriers, cached retention and cleanup must still pass. |
| `obsolete-metadata` | Remove only the newer-observation skip in the `described` loop and the merge of newer `before.observations` in `reload`. | Only `cached-retained` for `SERVED`, `ABSENT` and `REFUSED` in `list` and `describe` (6 rows). All 11 HTTP-before-release assertions and every value/version/type/refusal guard must still pass. |

The terminal summary says `control=CAUGHT` only for that exact failure set, with every other required row passing and no missing, unknown or unrelated native failure.
A caught control still has summary verdict `FAIL` and native test exit 1; the exit alone proves nothing.
Head requires native exit zero, all 72 required rows passing and a passing terminal summary:

```bash
test "$(cat "$OUT/head/test-exit-code")" = 0
jq -e -s 'length == 73
  and ([.[].row] | unique | length == 73)
  and ([.[] | select(.row != "summary") | .verdict] | all(. == "PASS"))
  and (.[-1] | .row == "summary" and .verdict == "PASS"
    and .failed == [] and .unknown == [] and .cleanup_finished)' \
  "$OUT/head/evidence.jsonl"
```

Build/start failure, a missing input, an earlier timeout, `UNKNOWN`, failed cleanup or a different failure never catches a control.
A build-only summary is not a process result.
No process, ticker or control result is implied by compiling this driver.

## Actual-process held-read driver

`cmd/cipherd/held_process*_test.go::TestCipherdHeldReadProcess` is an opt-in `heldreadsprocess` build.
It drives compiled brokers, not an in-process Machine or an HTTP replacement for a broker.
Every scenario starts the existing `dev-broker.sh` with supplied binaries and its own whole database.
The Go driver takes readiness and exports from the complete canonical banner through `internal/cipher/ciphertest.RigBannerExports`, which runs `lib/rig-banner.sh` on a private snapshot.
The decoder refuses duplicate opening lines, ignores exports outside that block and returns decoded paths containing spaces or apostrophes without evaluating log text.
Extra brokers reuse `lib/exec-env.sh`'s `broker_env_of` and `with_broker_env`, the launch boundary used by `dev-stack.sh` and `lib/check-stack.sh`.
The latter's `start_extra_broker` waits for an airlock proxy port, which an AWS read-stand broker does not bind, so this driver waits for the real API bind instead.
The first broker's listening address is read through `lib/check-stack.sh::log_records`.
The processes share that database and public audience; each HTTP client stays pinned to its intended process.
Only the broker-move scenarios deliberately give a writer a different audience.
Recorded writer and receiver PIDs identify the actual `cipherd` processes, not the canonical launcher shell.
The driver checks each process's exact NUL-terminated command line separately from the digest of its live `/proc/<pid>/exe` image against the supplied executable.
It opens that proc image directly, rather than reopening the resolved pathname, so replacing an executable on disk cannot stand in for the running image.
`TestHeldProcessIdentityRejectsMismatchedLiveImage` exercises a live Bash process whose `argv[0]` names the trusted executable, checks the independent argv requirement, and repeats the image checks after replacing the running executable's pathname.

The main matrix leaves `BROKER_PROJECT_ACCESS_URL` unset.
It needs no Dispatch access API.
The judge rows use the existing `proxyrulestest` model, metadata and judge-data providers for synthetic provider replies, with the real broker judge performing the decision and database writes.
Those providers answer no held request, pending answer, policy decision or request transition.
The secret provider is the existing `awstest.ReadStand`, reached by the real AWS SDK with synthetic credentials.
Separate writer and receiver stands share one `awstest.Local` while keeping attributable gates and value-free event sequences.

### Held build and run inputs

Run the builds and process proof in an external builds Job, not an issue pod.
All path inputs are absolute and live on the run's scratch disk.
The runtime needs Linux `/proc`, Bash, jq, curl and psql.
The build needs Go 1.27.3 and the candidate checkout's Git metadata.
No Docker, browser installation, cloud credential, production database or transcript is needed.

| Input | Contract |
| --- | --- |
| `HELD_ACTION` | Required `build` or `run`; run never builds a missing executable. |
| `HELD_LABEL` | Required `head`, `omitted-notify`, `synchronous-listener` or `polling-500ms`. |
| `HELD_SOURCE_ROOT` | The complete candidate checkout, including the uncommitted proof sources and its Git metadata. |
| `HELD_CAPTURE` | A new capture directory for this invocation; an existing `evidence.jsonl` is refused. |
| `HELD_INPUTS` | Run-only absolute path to a successful build invocation's retained `inputs` directory; forbidden in build mode. |
| `HELD_POSTGRES_URL` | Run-only URL of an owned disposable PostgreSQL server at a literal loopback IP, with `CREATEDB`, explicit `sslmode=disable` and no database override. The named database itself is not emptied or migrated; `dev-broker.sh` owns each created database. |
| `HELD_HEAD_CAPTURE` | Required for a control run: the complete passing head run's capture, including its externally recorded zero `test-exit-code`. |
| `BASELINE_SHA` | Explicit comparison commit, checked through `internal/testbaseline.Commit`; not inferred from a branch. |
| `TMPDIR`, `HOME`, `GOCACHE`, `GOMODCACHE`, `GOTMPDIR` | The external run's scratch locations. `TMPDIR` must be absolute. |

Use a private environment for a URL that contains a password, never a command argument, Job argument or shared input artifact.
Never use a sessions database.
The test's transparent database-wire observer requires a literal loopback IP and explicit `sslmode=disable`; it refuses a remote connection rather than downgrading its TLS.
It forwards authentication privately and retains no password, parameter body or backend cancellation key.
It forwards a valid PostgreSQL CancelRequest unchanged on its separate one-packet connection and relays the backend's close without counting a request-row execution or transition.
`TestHeldDatabaseObserverCancelsInFlightStatement` uses `testdb.DatabaseOn` on `LEGION_TEST_PG_DSN` to make an empty disposable database, then waits for the target backend's row-lock wait through `pg_blocking_pids`.
The real pgx cancellation must traverse the observer, return PostgreSQL `query_canceled` on that exact backend and leave it usable for the next request-row execution.
This regression is separate from `caller_cancelled`, which cancels the HTTP caller after its initial SQL read has completed.
The normal five-second held fallback, one-second wake bound, five-minute policy refresh and production clock remain unchanged in the head.

From the candidate's `packages/envoy`, with those inputs exported and `OUT` an absolute scratch output directory:

```bash
go test -tags=heldreadsprocess -c -o "$TMPDIR/held-bootstrap.test" ./cmd/cipherd
DRIVER="$TMPDIR/held-bootstrap.test"
HELD_ACTION=build HELD_LABEL=head HELD_CAPTURE="$OUT/held-head-build" \
  "$DRIVER" -test.run '^TestCipherdHeldReadProcess$' -test.v -test.timeout=30m
code=0
HELD_ACTION=run HELD_LABEL=head HELD_INPUTS="$OUT/held-head-build/inputs" \
  HELD_CAPTURE="$OUT/held-head" \
  "$DRIVER" -test.run '^TestCipherdHeldReadProcess$' -test.v -test.timeout=90m || code=$?
printf '%s\n' "$code" >"$OUT/held-head/test-exit-code"
```

Stop on a failed build; it is unknown evidence, not a caught control.
Build mode uses `cmdtest.BuildCommand` once for each of the six names that `DEV_BROKER_BINARIES` requires: `broker`, `dev-oidc-issuer`, `dev-airlock-stands`, `agent-secrets`, `agent-secrets-helper` and `agent-secrets-devrelay`.
Every Go-written executable copy uses `programfile.Write` and its fork-lock guard.
The canonical shell harness copies supplied executables with `cp`, as before.
Run mode requires all six executable files and verifies their SHA-256 values before starting anything.
There is no runtime fallback build in the driver or its supplied-binary launcher.

`inputs/manifest.json` records label, source root, HEAD, baseline, complete candidate and effective-module SHA-256 values, every source-file digest, build flags, Go build settings and binary digests.
The effective digest substitutes the retained overlay bytes.
Every actual child is checked against the supplied broker's command path and executable digest.
The source root and retained inputs must remain available at their recorded absolute paths for run mode.
Rebuild the private inputs when moving a candidate to another path or machine.
An inherited `ENVOY_TEST_GO_OVERLAY` is refused: the label's build generates and retains its own single-file mutation instead.

### Held observations and complete matrix

There are 262 required run rows and one terminal `summary`.
The driver lists the exact required IDs in that summary; a subtest-only run leaves the other rows `UNKNOWN`.
`inputs` and `cleanup` are required.
Each of the 34 writer cases has `started`, `atomicity`, `notifications`, `wake`, `response` and `budget` rows:

| Writer group | Actual operations and retained cases |
| --- | --- |
| Decisions | `approve`, `deny`, `judge_approve`, `judge_deny`: the broker's own OIDC approval page or actual judge runner, never a relayed secret-decision bypass. |
| Shared ends | `cancel`, `expiry`, `signin_off`, `zero_rows`, `already_terminal`, `batch_1000`: authenticated cancellation, actual boot sweeps, no-change/terminal operations and exactly 1000 held request IDs. |
| Audience changes | `broker_moved`, `broker_moved_reused_grant`: authentic asks signed for the old and current audiences; the latter must retain and reuse the actual approved grant. |
| Judge hand-over and non-wakes | `judge_handover`, `judge_unknown`, `judge_no_hold`, `judge_lapsed_hold`, `judge_terminal`: gated real model replies reach the actual judge writer. The terminal fixture is ended through the real broker before the hand-over attempt. |
| Enrollment ends and carry | `enrollment_end`, `enrollment_lease`, `enrollment_carry`, `enrollment_conflict`, `credential_revoke`, `enrollment_dormant`: real launcher revoke, boot sweep, conflict recovery or authenticated listed-account revoke. |
| Ownership | `adoption_changed_owner`, `adoption_same_owner`, `handover_same_owner`, `adoption_terminal`, and `resolved_person_pod_owner_mapped`, `resolved_person_pod_owner_unmapped`, `resolved_person_pod_owner_remapped`: real enrollment/revoke paths, with both changed-owner refusal and same-owner non-wakes. |
| Rollback | `rollback_decision`, `rollback_judge_handover`, `rollback_adoption`, `rollback_enrollment_end`: the actual writer reaches COMMIT and an owned deferred constraint refuses it; request state, audit/event counts and notifications must remain unchanged. |

SQL prepares only isolated fixture facts: deadlines, carry age, hold columns and the resolved-person-pod identity shape.
Resolved-person launchers use a signed device authorization, the canonical listed-account code lookup and approval, and an actual launcher-signed session enrollment.
The approved issuance chain remains intact; changing a token login's operator or clearing its subject does not establish that chain.
Cancellation uses session proofs on `POST /v1/requests/{id}/cancel`; launcher-signed enrollment deletes must complete with the route's empty `204`, not a JSON `200`.
The existing `storetest.ClonePendingRecords` expands the signed batch fixture.
SQL does not perform an ending state transition on behalf of a writer.
The zero-row case observes an actual process sweeper's zero-row request update, not merely a successful process start.
Each process has its own database-wire observer, so another broker cannot satisfy its zero-row count or COMMIT gate.
A replacement receiver gets a fresh observer, even after its predecessor has stopped, and subsequent held reads use that replacement's observer.
Before any peer is used, its observer must confirm one current shared LISTEN connection after PostgreSQL commits the LISTEN transaction.
Ordinary peers must also complete their own initial request sweep; retained predecessor writes or listener sockets cannot satisfy either readiness condition.
An intentionally staged boot waits for its own LISTEN but not for the sweep that the scenario deliberately holds.
Non-writer processes use the existing `BROKER_SWEEP_SECONDS=60` setting, with their initial request sweep observed before fixtures are staged.
Before a measured writer operation, their next sweep selectors are gated and later released; the observer drops no SQL write.
The intended boot writer reaches its first real sweep selector before the original held GETs start.
For the extended protocol, the gate holds Bind, before PostgreSQL starts the SELECT portal and fixes its snapshot; holding Execute alone would retain an earlier snapshot.
Simple-query selectors are held before their Query frame is forwarded.
Only after those GETs authenticate are deadline, lease and carry facts made eligible and that selector released.
The intended process's own backend must then execute the zero-row update or reach the changed COMMIT gate.
This removes peer startup from the held interval without changing the held fallback, response bounds, row budget or control failure sets.
The sign-in-off peer also clears the inherited sign-in settings through the existing sign-in-off fixture.
For the uncertain-judge case the database observer deliberately loses the client's connection immediately before COMMIT while retaining the original upstream transaction's lock.
The real judge must record `applied=unknown` on another connection without clearing or waking the hold.
The observer then closes the abandoned upstream transaction, rolling it back.
That deliberately staged connection-loss row is distinct from a process killed by infrastructure, which is unknown evidence.

For changed operations the observer holds the actual writer immediately before forwarding COMMIT.
An independent database connection must still see the old request fields and old audit/event counts.
A separate real LISTEN connection drains a committed marker and must see no escaped request hint.
After release, the observer records the COMMIT bracket and its backend PID.
The independent LISTEN records every actual committed request-ID payload and sender backend PID.
Every ending response must finish within one second of the pre-forward commit timestamp, a lower bound on the commit itself.
Its stable fields must agree with the independent stored snapshot, and its state, record ID, judge bit and derived approval URL must agree with the final successful actual `Machine.Status` result that produced that GET.
An old owner must instead receive the exact `403 NOT_YOURS`.
No-change and rollback cases retain their original held deadline and request-row budget.
Each original GET has a recorded client start and first row execution, which bracket its server arrival.
Every non-ending or rollback response, including `judge_unknown`, must complete no earlier than client start plus the original wait, and no later than first row execution plus that wait and the existing one-second completion bound.
Active-judge hand-over remains a separate prompt-wake case.
Zero-row and already-terminal atomicity compare coherent stored fields and audit/event counts before and after the actual operation and require no committed hint.
Zero-row evidence includes the intended process's real zero-row update backend and completion time.
Terminal wake observations require the original response within one second of its start and agreement with the stored terminal row; they are not constant passing rows.

The observer recognizes the exact 27-column Status SQL projection at Parse and copies that classification into each Bind/Execute.
It validates the row UUID against the bound request UUID and decodes only UUID, state, record ID, database-computed judge bit and stored `judge_until`.
Bind result formats may be absent (all text), one code for all columns, or one per column; both text and binary encodings and nullable record/deadline fields are supported.
Cached prepared executions need no new RowDescription: the exact Parse projection and that execution's Bind formats remain the decoding contract.
A rejected Status Bind keeps any request UUID recoverable from its first parameter in the complete trace, but never supplies a snapshot.
Only one complete successful Status row may be attached to an execution, and that immutable whitelist is recorded beside its existing execution count and completion.
The driver binds each isolated, sequential GET's recorded complete-body endpoint to its final successful Status execution.
Missing, malformed, overlapping, incomplete, multi-row or unrecognized Status observations are `UNKNOWN`, never an older guessed snapshot or the answer's own bit.
Complete secret reads are excluded only from Status selection; they remain counted and fail the existing request-only/budget checks.
Stored atomicity snapshots keep state, enrollment, grant, record, approver, decision actor/detail/time, lifetime, unchanged judge deadline and audit/event counts.
They do not recompute `judge_deciding` at a later `now()`: that time-dependent value cannot establish what the earlier GET observed.
All independent stored-field, ownership, event/audit, rollback, notification, deadline and statement-budget assertions remain in place.

The observer binds its loopback listener through `internal/testport`.
Its scenario waits retain their caller context and shorter cancellation/deadline: this module's `testwait.Receive` and `Until` use the binary deadline and take no caller context, so substituting them would change the scenario contract.
No generic wait or relay framework is added.

The 12 timer cases have `started`, `response`, `cadence` and `budget` rows:
`lost`, `reconnected`, `idle`, `unrelated_ids`, `duplicate_pending`, `short_wait`, `before_initial_snapshot`, `after_initial_snapshot`, `judge_lapse`, `held_deadline`, `already_lapsed` and `caller_cancelled`.
The loss cases drop the exact request notification at the real receiver socket; the reconnect case then closes that receiver's single shared LISTEN socket and observes a new backend.
They must expose the actual committed end within five seconds without an early periodic reread.
The snapshot races hold the real initial SQL execution or its completed result, not an in-process callback.
The duplicate case queues twenty distinct-commit hints and uses a later real secret-worker SDK entry on the same listener to acknowledge that the callbacks preceded release of the initial result.
After cancelling the original client, `caller_cancelled` observes beyond one five-second fallback plus the existing half-second cancellation grace.
The receiver must count exactly one cancelled session answer within one second of cancellation and no failed session answer on its existing metrics port, and perform no later request-row or secret reads.

The wire observer counts executed request-row statements, including prepared-statement reuse, initial visibility and terminal reads.
It also counts separate secret reads against the request ID, which the status route must not make.
Every hold retains `reads <= floor(W/5s)+2`.
Periodic read `n` cannot precede client start plus `n*5s`; client start precedes the broker's arrival and snapshot timestamp, so this external lower bound needs no timing tolerance.
Genuine ending snapshots, a DB-clock judge lapse, the final short deadline and the one coalesced duplicate burst are distinguished from periodic reads.
The existing fake-clock tests still assert exact internal scheduling.
The judge-lapse and active-hold rows use a separate direct read-only connection to the same owned PostgreSQL database as the staging connection.
The driver checks database, address, port and postmaster-start identity before measurement; it adds no request-row query to the sampler.
While the GET runs, the observer records each sample's monotonic Go send `s_i`, PostgreSQL `clock_timestamp()` value `p_i`, and monotonic return `r_i`.
Sampling starts before client start and continues through a completed sample sent after the client's recorded complete-body endpoint `H = answer.At`.
Classification uses the original in-memory monotonic timestamps, before JSON serialization, not SQL completion, server-byte inference, inspection time or an after-the-fact clock query.
For an event `x`, `lo(x)` is the latest `p_i` whose `r_i <= x`; `hi(x)` is the earliest `p_i` whose `s_i >= x`.
Both sides are expanded by one microsecond for PostgreSQL representation uncertainty.
The series must have ordered, nonoverlapping brackets, monotone finite microsecond database values and consistent adjacent and whole-prefix clock rates.
The proof assumes a monotone PostgreSQL clock within 1000 ppm of Go's monotonic rate, rejects observed violations and records that assumption explicitly.
Samples cannot prove clock discipline or exclude an unobserved step and reversal between samples.
No clock offset is estimated, and the observer's ten-millisecond sampling pace changes no product clock or timer.

For the unchanged staged judge deadline `J`, a final pending Status snapshot with a false database judge bit establishes the lower lapse boundary.
A valid `hi(H) < J+1s` proves prompt completion; a valid `lo(H) > J+1s` proves lateness.
An unresolved interval or missing precision is `UNKNOWN`, not a rounded pass or product failure.
The active-hold row instead requires the final actual held bit and a valid `hi(H) < J`; a valid `lo(H) >= J` fails that timing condition.
First/next fallback geometry uses the conservative directions `J > hi(began)+5s` and `J+1s < lo(began)+10s`, tightened further by the stated rate uncertainty.
The initial and first-fallback actual Status snapshots must still show the hold, and the final snapshot must show it released with the same `J`.
If that crossing is not established, the lapse scenario cannot pass.
These checks retain the one-second lapse grace, five-second cadence, original wait deadline and `floor(W/5s)+2` request-row bound.
The unchanged exact-clock tests separately cover a boundary crossed during a paused status read.
An independently established response, stored-field or actual-snapshot mismatch remains `FAIL` even with ambiguous clock evidence.
The other non-ending timer responses retain the same original-deadline bracket, so ignoring a short held deadline until the next five-second fallback fails the response row.

Eight `secret/` rows prove the blocked-worker case.
The writer first completes a real authenticated POST reread, whose normal production notifier fans out.
Only the receiver's distinct `DescribeSecret` gate is held.
Its entry acknowledges the actual AWS SDK request and frozen successful provider response.
The only receiver HTTP request is the held status GET, and the stand must observe no intervening scheduled ListSecrets.
The same held response must finish within one second of a real cancellation commit while that exact SDK gate is still held.
After release the original response must be complete and the exact provider request must complete successfully.
The receiver's actual `fan-out` worker log and exactly one shared LISTEN backend establish worker and process attribution.

### Held exact-candidate controls

Build and run all three controls against the complete passing head, with the same already-compiled driver:

```bash
for label in omitted-notify synchronous-listener polling-500ms; do
  HELD_ACTION=build HELD_LABEL="$label" HELD_CAPTURE="$OUT/held-$label-build" \
    "$DRIVER" -test.run '^TestCipherdHeldReadProcess$' -test.v -test.timeout=30m
  code=0
  HELD_ACTION=run HELD_LABEL="$label" HELD_INPUTS="$OUT/held-$label-build/inputs" \
    HELD_HEAD_CAPTURE="$OUT/held-head" HELD_CAPTURE="$OUT/held-$label" \
    "$DRIVER" -test.run '^TestCipherdHeldReadProcess$' -test.v -test.timeout=90m || code=$?
  printf '%s\n' "$code" >"$OUT/held-$label/test-exit-code"
  test "$code" -eq 1 || exit 1
done
```

Each label's build retains `inputs/mutation/<file>`, `inputs/mutation/identity.json`, `inputs/overlay.json` and the complete source/binary manifest.
The private source anchor must match exactly once.
No control edits the checkout or enters a serving build by default.
The run verifies the complete candidate digest, exact mutated effective digest, same baseline/HEAD, same driver bytes, different broker bytes, complete passing head rows and the head's actual zero exit status.

| Label | Private mutation | Exact required failures; every other required row must pass |
| --- | --- | --- |
| `omitted-notify` | Remove only `applyDecisionAttempt`'s decision notification; retain its actual update and commit. | The `notifications` and `wake` rows of `approve`, `deny`, `judge_approve` and `judge_deny` (8 rows). Original complete responses, atomicity, budgets and all other writers still pass. The blocked-worker case deliberately ends through cancellation, so it remains unaffected. |
| `synchronous-listener` | Run the actual secret refresh inline in the Hub's secret callback rather than enqueueing it. | Only `secret/http-before-release`. The same request, worker and provider must all complete after release; a different failure does not catch this control. |
| `polling-500ms` | Change only the five-second held fallback constant to 500 ms. | Both `cadence` and `budget` of `idle`, `unrelated_ids`, `duplicate_pending`, `short_wait`, `judge_lapse`, `held_deadline` and `already_lapsed`; `cadence` alone of `lost` and `reconnected`; and `budget` of `zero_rows`, `judge_unknown`, `judge_no_hold`, `judge_lapsed_hold`, `enrollment_dormant`, `adoption_same_owner`, `handover_same_owner`, `resolved_person_pod_owner_mapped` and all four rollback rows (28 rows). |

`manifest.json` also lists these literal `must_fail` and `must_pass` IDs.
Build and run share one definition of each label's mutation and ordered failure/pass declarations.
Before accepting inputs, run requires both stored declarations to match the driver exactly and the retained mutation target to match the label.
Missing, stale, reassigned, duplicated or reordered declarations are refused, not repaired.
The passing head's embedded manifest must declare no required failures, all 262 required passes, label `head` and no overlay.
The terminal summary uses the driver's canonical failure set, never a set supplied by the stored manifest.
It says `control=CAUGHT` only for that exact failure set, with every other required row passing, no unknown row and cleanup complete.
A caught control still has summary verdict `FAIL` and raw driver exit `1`; that exit alone proves nothing.
Measured `FAIL` rows fail the native test only when the terminal summary is written, after cleanup.
Until then, a native test failure identifies an unrelated error, including provider-evidence output or teardown errors.
Such an error adds a `driver` `UNKNOWN` without replacing any measured `FAIL`, and forces `control=NOT_CAUGHT` even when the exact expected failure set is present.
Head requires exit zero, all 262 required rows passing, and a passing terminal summary.
For example, the head row-set check is:

```bash
test "$(cat "$OUT/held-head/test-exit-code")" = 0
jq -e -s 'length == 263
  and ([.[] | select(.row != "summary") | .verdict] | all(. == "PASS"))
  and (.[-1] | .row == "summary" and .verdict == "PASS" and .cleanup_finished)' \
  "$OUT/held-head/evidence.jsonl"
```

For a control, require its recorded raw driver exit to be exactly `1`, all 263 rows, `summary.control == "CAUGHT"` and `summary.unknown == []`.
Treat missing inputs, a failed build/start, skip, unfinished row, infrastructure kill, failed cleanup or unrelated error as `UNKNOWN`, never an accepted control.
A build-only summary is not a process result.
A terminal evidence write, sync or close error attempts to invalidate `evidence.jsonl` by renaming it to `evidence.jsonl.incomplete`, or removing it if the rename fails.
If both operations fail, the driver panics and exits `2`; the file may remain readable with a complete terminal candidate.
Reject that file regardless of its summary, and retain the raw driver's exit status rather than a wrapper's collapsed failure status.
Never consume the incomplete file as a process result.
`TestHeldEvidenceNativeErrorsCannotCatchControls` exercises all three exact failure sets and passing head evidence through the real evidence writer in child test processes.
It checks native exit status and persisted rows with no added error, a native failure, a provider JSON write failure, an owned-file cleanup failure and missing cleanup.
`TestHeldEvidenceInvalidatesUnpersistedTerminal` checks file invalidation after a terminal write failure.
`TestHeldEvidenceRejectsUninvalidatableTerminal` checks native exit `2` after a real close error and refused rename/remove operations, even when a complete head or caught-control candidate remains readable.
`TestHeldInputsRejectStaleControlDeclarations` exercises accepted inputs and refused stale, relabelled, reassigned, duplicated and reordered declarations, including a mutation target from another control.
`TestHeldPassingHeadRejectsStaleControlDeclarations` refuses stale head manifests even when their surrounding evidence has every required passing row and a recorded zero exit status.
Both regressions read retained JSON in child test processes and check native exit status and whether validation accepted the inputs.

From the candidate's `packages/envoy`, run the snapshot and clock regressions separately from the full affected-process proof:

```bash
BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set the owned disposable PostgreSQL URL}" \
  LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" \
  GOMAXPROCS=2 GOFLAGS=-p=2 go test -tags=heldreadsprocess ./cmd/cipherd -run '^(TestHeldStatusSnapshotFormatsAndPrivacy|TestHeldStatusSnapshotRejectsAmbiguousEvidence|TestHeldStatusSnapshotBindsFinalExecution|TestHeldStatusSecretReadPreservesBudgetFailure|TestHeldStatusResponseUsesObservedJudgeBit|TestHeldStatusObserverCachedPreparedSnapshots)$' -count=1 -v -timeout=2m
BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set the owned disposable PostgreSQL URL}" \
  LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" \
  GOMAXPROCS=2 GOFLAGS=-p=2 go test -tags=heldreadsprocess ./cmd/cipherd -run '^(TestHeldClockClassifiesRecordedLapseCompletion|TestHeldClockRejectsMissingAmbiguousAndInvalidEvidence|TestHeldClockRecordedBodySurvivesDelayedInspection)$' -count=1 -v -timeout=2m
```

`LEGION_TEST_PG_DSN` must be nonempty and name the owned disposable loopback PostgreSQL server with `CREATEDB`.
Both commands pass that URL as `BROKER_TEST_DATABASE_URL` for `storetest.URL` and retain `LEGION_TEST_PG_DSN` for the direct clock regression.
Require every named test to pass with no skips in the verbose output; a zero exit status with `--- SKIP` is not verification.
The snapshot tests exercise the actual product Status query in both cached-prepared and text modes, immutable per-execution results, null/binary/text decoding, privacy, ambiguous final executions and public bits/URLs that disagree with the actual snapshot.
The `ambiguous-final-bind` subtest sends an extra Status parameter through the real owned wire observer in text and binary UUID formats; its attributed final execution must prevent fallback to an earlier successful snapshot.
`TestHeldStatusSecretReadPreservesBudgetFailure` keeps a complete secret read in the original trace/count/budget checks while selecting the valid final Status snapshot.
They also hold the independent stable response comparisons to changed state, grant, record, approver, lifetime, decision actor/time/detail and judge deadline.
The real-clock helper regression sends complete HTTP bodies through `heldSend` while the direct read-only PostgreSQL sampler runs.
An on-time recorded body inspected only after the boundary must still classify on time; a body genuinely withheld beyond that boundary must classify late.
That HTTP server tests the measurement helper, not a replacement broker, and its metadata-like JSON keys cannot overwrite the observer's completion timestamp.
Pure-data classifier records cover straddling and exact interval edges, missing samples/precision/monotonic readings, invalid order/rates, clock discontinuities, server mismatch and invalid fallback geometry; they install no fake product clock.
These regressions add no public control label or failure row and do not imply an executable-process pass.
Run the affected actual broker cases and the unchanged exact 8/1/28 control sets through the external build/run proof.

The safe capture consists of `evidence.jsonl`, the source/binary identities, retained private mutation inputs and per-scenario `*-provider.json` files from `ReadStand.Events`.
It contains only synthetic IDs/status fields, timing brackets, statement-count deltas, digests and value-free provider events.
Do not upload raw child output, process arguments/environments, OIDC URLs/cookies, credential files or the harness work directories.
The driver's teardown stops its owned processes and connections, requires the canonical harness to confirm database disposal, and removes its private temporary directories before the terminal row.
The broader check can drive the held case directly through this build/run surface; no placeholder wrapper case is required.

## aws-moto-check.sh

Runs the built `agent-secrets` against moto's AWS, with no AWS account:
`cmd/cipher/secret_moto_test.go`'s `TestTheBuiltCLIAgainstMoto` (build tag
`moto`), which creates IAM users `writer` and `nobody` in moto, writes them as profiles,
turns moto's IAM checks on, and runs the secret forms under each source of the AWS SDK's
own order: access keys in the environment, which outrank `AWS_PROFILE`; `AWS_PROFILE`;
`AWS_DEFAULT_PROFILE`; and the rest of the default chain (a container credentials
endpoint the test serves), reading each form's `using` line. A profile variable that names
a profile the AWS config does not hold stops the command before that endpoint signs in.

```bash
packages/envoy/scripts/aws-moto-check.sh [BINARY]
```

It starts `moto[server]==5.2.5` through `uvx` on a free loopback port under the account
the tests' key ARN names, runs the test with `AGENT_SECRETS_BINARY` set to BINARY (empty:
the test builds the CLI from this tree), stops moto, and exits with go test's status; the
test fails, and never skips, without `AGENT_SECRETS_MOTO_URL`. A release binary as BINARY
is the negative control. moto ignores a policy's conditions and refuses with an XML
`AccessDenied` rather than `AccessDeniedException`, so this proves no IAM policy, and
the refusal's text is proved in process only. It needs uv, curl, python3 and go.

## airlock-lean-axioms.sh

This script holds the airlock model's theorems to the axioms Lean's own kernel admits.
The `formal-models` job and `k15` of `airlock-check.sh` both run it.
Both count the `#print axioms` lines of `Axioms.lean`, so both check each theorem added there.

```bash
packages/envoy/scripts/airlock-lean-axioms.sh packages/envoy/internal/cipher/proxyrules/lean
```

It runs `lake env lean Axioms.lean` in that directory and writes what that printed to
its stdout, so a reader of either log sees the axioms. What is wrong goes to stderr
and exits 1: an axiom outside `propext`, `Classical.choice` and `Quot.sound`, a
`sorryAx`, a count of printed theorems other than the number of `#print axioms` lines
in `Axioms.lean`, or a `lake env lean` that failed. `--axioms-file PATH` keeps a copy
of the axiom text for a caller that reads it back, which is what `k15` does for its
result block; `--help` prints the usage, and a usage error exits 2.

## airlock-clients.sh

Installs the clients checks `k6` and `k7` drive — the Azure CLI, the Google Cloud CLI,
Pulumi with the Tailscale provider, and boto3 — each at a pinned version whose SHA-256
is checked before anything of it runs, under `${TMPDIR:-/tmp}`, and prints the exports
a check needs on stdout. A Legion issue pod has no Pulumi and no boto3, and a pod on a
worker image from before dispatch://INFRA-3257 has no `az` and no `gcloud` either. An
image since then carries both, and the script still installs its own, first on the
`PATH` its exports set, so the checks drive the same versions on every digest:

```bash
eval "$(packages/envoy/scripts/airlock-clients.sh)"
```

Everything it says about itself goes to stderr and every line of stdout is an export
(`PATH`, `CLOUDSDK_PYTHON`, `PULUMI_HOME`, `UV_CACHE_DIR`, `AIRLOCK_BOTO3_PYTHON`,
`AIRLOCK_PULUMI_TAILSCALE_VERSION`, `AIRLOCK_CLIENTS_DIR`), so the line above is the
whole of how a caller uses it; `airlock-check.sh` runs it that way for `k6` and `k7`.
A second run finds what the first installed and fetches nothing: each client sits
beside a stamp file holding the version and the digest the script pins, and a stamp
that matches is the install. `--dir DIR` installs elsewhere, `--force` fetches again,
`--help` prints the usage, and a usage error exits 2.

Every fetch is a download with a checksum, this repository's one toolchain pattern
(`.github/actions/install-elan/install.sh`,
`packages/daemon/docker/worker.Dockerfile`): the bytes are written to a temporary
name, their SHA-256 is compared with the pinned digest, and only then are they
unpacked or installed. A digest that does not match leaves nothing behind and ends the
run. The two Python clients are pinned that way rather than by `uv run --with
<package>==<version>`, which pins the version but checks no digest: their wheels are
fetched and checked, then installed with `uv` into an environment of their own, so the
client itself is the pinned and checked artifact and `uv` resolves its dependencies
from that wheel's own requirements.

## airlock-mutants.sh

Proves that the airlock's differential fuzz test, the Lean proofs, the proxy's own tests and
the policy's and the request state machine's tests catch a defect. Each file of
`internal/cipher/proxyrules/testdata/mutants`, `internal/cipher/proxy/testdata/mutants`,
`internal/cipher/policy/testdata/mutants` and `internal/cipher/requests/testdata/mutants` is one
defect as a unified diff; for each, the script copies `packages/envoy` to a fresh directory under
`$TMPDIR`, applies that one patch there, and requires the copy to fail — a `go-*.patch` under the
comparison fuzz test over the committed seed corpus, a `lean-*.patch` under `lake build` or, when
it still builds, that same comparison against the mutated model, and a `proxy-*.patch`,
`policy-*.patch` or `requests-*.patch` under every test its own `# must fail: <Test>` lines name,
in that package. By default, a `proxy-*.patch` must fail each of those tests in both runs of the
proxy package's `TestMain`, the run of an HTTP/1.1 client and the run of an h2-only one: a named
test that passes, skips or ends with no verdict in either run is not a catch, and the `FAIL:` line
names the test and the run, and for a run with no verdict what ended it: its deadline or a kill,
or the test binary itself, with its exit status. A `requests-*.patch` needs the Postgres
`BROKER_TEST_DATABASE_URL` names. Without one it is not run: it prints `UNKNOWN:`, the summary
names it, and the run exits 3, so a check that reads the exit never takes a mutant nobody ran for a
caught one.
`--skip-database-mutants` leaves those mutants out on purpose: each prints `SKIPPED:`, the summary
lists them, and they alone do not make the run exit 3. Each `proxy-*`, `policy-*` and `requests-*`
mutant's named tests run first on an unpatched copy and must pass there, a proxy mutant's in both
runs: one that fails there (a database that refuses connections, a test broken on the head) is
reported `UNKNOWN:` and not run, since its failure would read as a catch. A run in which no mutant
ran exits 3. A mutant nothing catches fails the run.

If a proxy mutant's defect affects only one protocol, add one `# fails in: http/1.1` or
`# fails in: h2` line to its header. Say in the header why only that run is affected.
Each named test must fail in that run. The script does not run the other protocol on the patched
copy. Each test must still pass in both runs on the unpatched copy. The script refuses any other
value, more than one `# fails in:` line, or a `# fails in:` line in a policy or requests mutant.
The `PASS:` line names the runs that caught the mutant.

Each named test of a `proxy-*`, `policy-*` or `requests-*` mutant runs in a test binary run of its
own (`go test -c` once per package of the unpatched copy and once per run of a mutant, then the
binary with `-test.run '^<Test>$'`), in each run it is held to, under a deadline of its own:
`-test.timeout` from `AIRLOCK_MUTANT_RUN_TIMEOUT`, whole seconds or minutes above `30s` (`90s` by
default; a wait of `internal/testwait` gives up 30 s before the deadline, so a row caught by a
give-up fails 60 s into its run), with a kill a minute past it.
For the proxy runs it sets `AIRLOCK_PROXY_TEST_PROTOCOL` to `http/1.1` or `h2`, which
makes the proxy package's `TestMain` run that one protocol alone; unset, `TestMain` runs both. One
`go test` of all the named tests would not do: a row whose wait gives up in the HTTP/1.1 run spends
the deadline of every later named test, and `go test` kills the binary in the h2 run before that
run gives a verdict, so the catch would rest on the HTTP/1.1 run of the first named test alone.

```bash
BROKER_TEST_DATABASE_URL=<a Postgres server> \
  packages/envoy/scripts/airlock-mutants.sh [--skip-database-mutants] [<name>...]
```

The `go-*` mutants compare against the model this checkout built, at
`internal/cipher/proxyrules/lean/.lake/build/bin/airlock-model` (`lake build` in
`internal/cipher/proxyrules/lean`); the script reads no `AIRLOCK_MODEL` of its caller's.
With no name it runs every mutant; a name is a patch's file name with or without
`.patch`. It prints one `PASS:`, `FAIL:`, `UNKNOWN:` or `SKIPPED:` line per mutant. It
exits 1 when any was not caught, else 3 when any was not run or none ran, else 0, and 2 when a
tool it needs is missing (`go`, GNU `patch` or `git`, coreutils `timeout` for the `proxy-*`,
`policy-*` and `requests-*` mutants, and `lake` for the model mutants) or
`AIRLOCK_MUTANT_RUN_TIMEOUT` is not a deadline it takes. `airlock-check.sh k15` runs it on its ten
`go-*` and `lean-*` mutants, which need no database. No patch ever touches this repository.

`bash packages/envoy/scripts/airlock-mutants-apply.test.sh` checks that every mutant patch of
those four directories still applies to the tree (`git apply --check -p1`, which writes
nothing), so a change to the code a patch mutates cannot leave the patch stale unseen. It needs
no database, model or Lean, and envoy-go-checks runs it. It exits 0 when every patch applies, 1
naming each one that does not, and 3 when it found no patch.

## listener-deploy-probe.sh

Watches an Envoy listener from a client's seat while its deployment rolls, and
judges whether any task refused `/v1` while it was in service. A rolling deploy
runs the old and the new task side by side, and a caller that resolves the
listener's name (Dispatch, the Legion daemon, every plugin) can reach either.
Every tick the probe resolves the name with `getent ahostsv4` (or takes the
tasks' addresses from `--targets`) and asks each address, and the name itself,
for `/healthz` and `GET /v1/sessions`. It needs bash, curl, getent and sed only
(no jq), so it also runs inside a listener task over `aws ecs execute-command` (with `ecsExec: true`).

```bash
ENVOY_TOKEN_FILE=<path to the listener bearer> \
  packages/envoy/scripts/listener-deploy-probe.sh \
  --url http://envoy-listener.internal.example:9020 --duration 300
```

Start it, then start the deploy (for example an ECS `--force-new-deployment`),
and let it run past the old task's exit. Options:

- `--targets <ip,ip>` — probe these addresses instead of resolving the name,
  e.g. both tasks' addresses from `aws ecs describe-tasks`.
- `--token-file <path>` — the listener's `/v1` bearer (default
  `$ENVOY_TOKEN_FILE`, then `$ENVOY_TOKEN`). The bearer reaches curl in a header
  file, never on its command line.
- `--interval <s>` (default 1) and `--duration <s>` (default 300; `0` runs
  until Ctrl-C, which still prints the summary).
- `--request-timeout <s>` (default 3, a decimal allowed) — how long each
  request may take, its connection included; the connection alone gets 1 s.
- `--send-to <session>` — also `POST /v1/messages/send` to that session at every
  target each tick, under one idempotency key per tick.
- `--dispatch-url`, `--dispatch-token-file`, `--dispatch-issue <KEY>`,
  `--dispatch-session <session>` (all four together), `--dispatch-mode btw|steer`
  (default `btw`), `--dispatch-every <n>` (default 10) — post a Dispatch issue
  message targeting the session every `n` ticks and record its delivery
  attempt's `state` (and `error`), or `http_<code>` (and Dispatch's `error`)
  when Dispatch refuses the post, which is how a Dispatch delivery during the
  overlap is observed.

Each tick prints one tab-separated line per target:
`ts target healthz_code healthz_status v1_code v1_error send_code dispatch_state`
(`000` when no whole answer came, with `v1_error` naming why for `/v1`: `no connection`,
`timeout`, `empty reply`, `connection reset`; `-` for a column that does not apply; the Dispatch
attempt rides the name's line). On exit it prints, per target, when it was
seen, how many ticks `/healthz` answered, and the `/v1` non-200 answers at the
ticks `/healthz` answered 200, counted by `code:error` with the first and last
time, then the sends and Dispatch attempts by outcome, then the verdict. A
signal ends the run the same way, whether it reaches the probe alone
(`kill <pid>`) or its whole process group, as Ctrl-C at a terminal and
`timeout -s TERM` send it. The group's signal also kills the request or the
sleep in flight. The target whose request it cut short, and each target after
it in that tick, print no line for that tick and are not counted; the summary
and the verdict cover every target line printed before it, and a Dispatch
message that tick had already posted.

### Verdict and exit codes

A target **fails** when `/v1/sessions` answers anything but 200 at any tick
where its `/healthz` answered 200 (whatever its `status`, `starting` included),
or when it never answers `/v1/sessions` 200 at all. A `/v1` request that times
out (the probe allows 3 s by default, less than Dispatch's 5 s client timeout), or whose
connection closes or resets without an answer (what Go's `net/http` does after
a handler panics), is a non-200 answer: `000:timeout`, `000:empty reply`,
`000:connection reset`. One that finds nothing listening right after `/healthz`
answered (curl exit 7) is counted in the summary, not judged a refusal: a
listener that stops closes its listening socket first, so the task stopped
between the tick's two requests. A target that never answers `/healthz` is
**unreached**: named in the summary, not failed (a stale A record during the
handover is one). With `--dispatch-*`, the run also **fails** when any Dispatch
message did not record `state` `sent`: a failed delivery attempt, or a post
Dispatch refused (`http_401:invalid bearer token` for a wrong Dispatch
bearer), and the verdict names each such outcome with its count.

| Code | Meaning |
|------|---------|
| 0 | At least one target answered `/healthz`, every target that did passed, and every Dispatch message recorded `state` `sent`. |
| 1 | A target failed, a Dispatch message did not record `state` `sent`, or no target ever answered `/healthz`. |
| 2 | Usage error, or every `/v1` answer of the run was 401 or 403: the bearer is wrong, not the listener. |
| 4 | A required tool is missing (`curl`, `sed`, or `getent` without `--targets`). |

A listener from before LEGION-456 keeps `/v1` closed until its durable binds,
so during a rolling deploy the replacement answers `/healthz` 200 `starting`
and `/v1` 503 `service starting` for most of a minute and the run exits 1. A
listener that opens `/v1` once its caches are warm passes.

The refilling answer is another cause. A listener answers `GET /v1/sessions`
`503` with `Retry-After: 5` and code `refilling` (`503:envoy: the agent list is
refilling; try again in a moment` in the summary) while it cannot stand behind
its copy of the session or interest bucket: before its first complete read of
the bucket (its closed `/v1` start gate gives this route the same answer, and a
cache warm-up that timed out opens `/v1` on a copy still being read), or once a
re-read has not completed for longer than its bound (2 minutes, or half the
bucket's `MaxAge` when that is shorter). Its `/healthz` answers 200 all the
while, so the target fails: a client that reached it then was refused the list
(INFRA-261).

`listener-deploy-probe.test.sh` proves the verdict over two fake tasks, one
Python process per case serving `127.0.0.1` and `127.0.0.2` on one port the
kernel chose, behind a fake `getent`, and that a `TERM` sent to the probe's
process group during its sleep or a request, or an `INT` during its sleep,
still ends in the summary and the verdict. Its other cases give the probe a
`sleep` that returns at once, since no verdict depends on the time between
ticks, and read the bounds each request is given; CI runs it in the `envoy-go-checks`
job, whose steps are in `.github/workflows/ci-job-envoy-go-checks.yaml`.

## daemon-release-gate.sh

Says whether every production reader of a message name runs a build of cybermonklabs/legion at or
after a commit: the reading a pull request quotes before it moves a producer onto the new form of a
name (dispatch://INFRA-3862). A Legion daemon whose image predates the both-forms reader takes an
issue event named in the new form for another project's and acknowledges it with no fact, so a
producer that moves first stops the fleet's workflow in silence.

```bash
packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> <commit>
packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> --listeners <commit>
packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> --clients [--dotfiles <dir>] <commit>
```

`--deployment` names the deployment repository whose Pulumi stacks pin the readers' images; it is
required, and the gate compiles in no deployment's name. Each stack's config keys are under its
Pulumi project's name, which the gate reads from that stack's own `Pulumi.yaml` (`name:`): a stack
whose `Pulumi.yaml` is missing, declares no name, or declares one Pulumi refuses (anything but
letters, digits, `_`, `.` and `-`) prints `UNKNOWN` by name, and no name is guessed.

The deployment's Legion projects are the files of its `legion/projects/` (`<nn>-<KEY>.yaml`, one
mapping of a project's settings each, in file-name order), as the deployment's legion program reads
them. Only a deployment with no such directory (GitHub answers 404) still declares them in the
projects list of `legion/Pulumi.prod.yaml`, as that program did before the files. Any other failed
listing, a listing of 1,000 entries or more (GitHub lists no more, so it may have stopped short),
an entry that is no file (a link or a directory), a file with no download URL (GitHub lists a
submodule so), a file that is not one mapping, a file that program refuses (a name that is not
`<nn>-<KEY>.yaml`, or a `key` that is not that KEY), and a deployment that declares no project
print `UNKNOWN` naming what the gate read. A file GitHub serves with any encoding but base64 (it
serves a file of 1 to 100 MB with encoding `none` and no content) is a file the gate cannot read,
never an empty one. A project whose `key` is no project key (`[A-Z][A-Z0-9]*`, which the list is
held to as the files are), whose `replicas` is no count, whose `daemon` is no boolean, or whose
image is no plain reference prints `UNKNOWN` by name: it is never skipped, and its image is never
read cut short.

Without a mode it reads the image each Legion daemon runs: each project's `daemonImage` when
set, else its `image`; a project at `replicas: 0` or `daemon: false` prints `SKIPPED` by name. An entry at
`runtime: tmux` runs its daemon on the project's host VM from `host.legionWorker`'s legion, not from
its `image` (deployment `legion/host.go`), and the gate reads no image for it: it prints `UNKNOWN`
by name, as does an entry on any runtime but `kubernetes`, the default. Each pin's
`org.opencontainers.image.source` and `.revision`
labels are read with `docker buildx imagetools inspect`, an OCI image index one platform at a time
(its `.Image.Config.Labels` is `null`), its `unknown/unknown` attestation entries left out, every
platform agreeing. A pin built from `https://github.com/cybermonklabs/legion`, or from a name the
deployment records as the same repository — the `repositoryRenames` pairs of its Legion projects,
which the daemon reads as `repository_renames`, so a build made as `sjawhar/legion` before the
transfer is a build of this repository — passes when GitHub's compare of `<commit>...<revision>`
answers `ahead` or `identical`, its line naming the rename; a pin built from any other repository
is refused by name and never compared. A revision label that is not a commit id, 7 to 40 lowercase
hex digits, prints `UNKNOWN` and is never compared: GitHub's compare resolves any ref, so a label
naming a branch (`main`) would compare as wherever that branch points now.

With `--listeners` it reads the listener pins the same way: envoy-cluster's `envoyImage`,
dispatch's `listenerImage`, which that stack sets on its listener in place of `envoyImage`, the
Dispatch server's (a dispatch stack that sets none reads `UNKNOWN`, since its deployment requires
that key, deployment `dispatch/main.go`, and the listener runs no other image), and envoy's
`listenerImage` when the deployment declares the VM hub, `gcp:NatsHub`, whose listener is that
pin's only reader. It judges the Dispatch server's own `envoyImage` too, under the key
`dispatch-server` and never in the listener's place: the server connects to the hub itself
(`cmd/dispatch`: its intakes in `startup_delivery.go` and its agent conversation relay in
`startup_message_bus.go`), and
`legacy-subjects-gate.sh`'s fact (a3) maps each user of the hub that may publish a notification
subject to one of these keys. The VM hub's removal deletes its pin with it, so the gate decides the
hub from the deployment's program, never from the pin: it fetches the deployment repository as one archive at
the head of its default branch and reads every Go file in it that is not a `_test.go`, outside
comments and strings, a link at its target. GitHub makes the archive as `git archive` does, which
leaves out each path a `.gitattributes` marks `export-ignore` and rewrites each it marks
`export-subst`, so the gate also reads the commit's tree (`git/trees/<sha>?recursive=1`) and holds
the archive to it: each Go and module file the tree holds must be in the archive, and each file it
reads must be the tree's blob, by git's own hash of it. A use of `NewNatsHub` anywhere but as the
name of the func that defines it, which Go declares only outside every brace, declares the hub, and
so does the hub's type token, `envoy-infra:gcp:NatsHub`, written as one string, anywhere but inside
the generated SDK's own `NewNatsHub` and as a `case` of its switch of the types it rebuilds: the
gate prints `VM HUB: <file>:<line> at <sha> uses NewNatsHub` (or `registers
envoy-infra:gcp:NatsHub`) and reads the pin, which, if absent, stays `UNKNOWN`. Used nowhere, every
file read, it prints `NO VM HUB: envoy/ at <sha> declares no gcp:NatsHub` and reads no VM pin. A
head, tree, archive or file it cannot read, a tree GitHub lists only in part, a file the archive
leaves out or changed, a Go or module file that is a Git LFS pointer, a hard link, a link that
leaves the repository, a submodule (a tree entry of type commit, or a `.gitmodules`), whose code
GitHub's archive does not hold, a local `replace` or `use` of `envoy/go.mod` or a `go.work` that
leaves it, and an `envoy/` with no Go file or no `go.mod` print `UNKNOWN`, so a missing pin never
reads as a hub that is gone. A stack pin that is no plain image reference prints `UNKNOWN` and is
never read.

With `--clients` it reads the clients that deliver to a session, each of which must carry the
client follow filter of `<commit>`, since an older one passes a frame in a form it does not match
in silence:

- In each `image` a running project names (each read once however many projects name it), and in
  the agent-session image the deployment's `sessions/` stack pins (`sessions/Pulumi.prod.yaml`
  `<project>:image`, `<project>` the name `sessions/Pulumi.yaml` declares; that image is built FROM
  the worker image and links its `/opt/legion/pi-envoy`), the two clients the worker build puts at
  `/opt/legion`: `/opt/legion/pi-envoy/package.json` and `/opt/legion/claude-envoy/package.json`
  must both be there, each the package it should be, and the image is judged by the commit its
  build ran at, which `/opt/legion/bin/legion version` in the same image prints (`legion <version>
  commit <sha>`). A manifest's version names no build: claude-envoy's keeps its source's static
  version, and pi-envoy's names a release only when a release build sets it. A `sessions/` stack
  or pin the gate cannot read prints `UNKNOWN` by name. The gate reads pins, not running pods: a
  session launched with an image of its own (a per-launch `--image`) runs clients outside them, and
  a pod keeps the image it started with until it is rolled or repinned, so right after a pin moves,
  `GATE OPEN` speaks for the pins while running sessions may still load the older pi-envoy.
- For each running project's daemon, its `daemonImage`, else its `image`. No session loads the
  clients of the daemon's own container, but the daemon installs `@sjawhar/pi-envoy@<version>` into
  a kept session pod on a stale-plugin relaunch (`packages/daemon/internal/daemon/kubernetes.go`,
  `ResolvedPlugins`): the project's `runtime.kubernetes.plugins` when its `legion.yaml` sets one,
  else the pair linked into the image's legion, which `legion version` prints on its second line
  (`plugins @sjawhar/pi-legion <v> @sjawhar/pi-envoy <v>`). That version is judged by the commit of
  its release tag, never by the image's build commit. The gate reads a project's `legion.yaml` from
  the deployment's rendering of it, `legion/testdata/<key in lower case>-legion.yaml`, which the
  deployment's `TestCommittedStackConfig` holds byte for byte to what its legion program renders
  (`renderLegionYAML`); the project files carry no `legion.yaml` key of their own. That program
  renders no `plugins` key today and refuses a project field it does not know, so the linked pair
  decides, and reading the rendering keeps the gate right if the program starts to set it. A
  rendering it cannot read or that sets no `runtime.kubernetes` (every kubernetes project's
  rendering holds it), a legion that links no pair where the rendering sets none, and a second
  line that names no pi-envoy version print `UNKNOWN`. A project with no `daemonImage` runs its
  daemon from its `image`, which is then judged both ways.
- Each command runs in the image with `docker run --rm --quiet --network none --read-only
  --cap-drop ALL --security-opt no-new-privileges --entrypoint`, and every text read from an image
  is printed with its control characters written as `\x<hh>`, so no image can print a line of the
  gate's own. An image not pinned by digest prints `UNKNOWN` and is never run: under a tag, docker
  runs whatever image it holds by that name. `docker run` pulls an image docker does not hold, and
  the gate leaves it there; each worker image is several gigabytes, so remove the ones a run pulled
  (`docker image rm <ref>@sha256:<digest>`) when you are done. A project on a tmux host prints
  `UNKNOWN`: its sessions run the host's clients.
- On this developer box, under `--dotfiles` (default `~/.dotfiles`): the `@sjawhar/pi-envoy` pin of
  `omp/plugins/package.json` and, where it differs, the copy installed beside it; each
  `claude-envoy@legion-plugins` install the dotfiles' Claude Code plugin record
  (`.claude/plugins/installed_plugins.json`) holds, by the manifest at its `installPath`, which must
  lie inside the dotfiles' `.claude`; and the claude-envoy version the marketplace `legion-plugins`
  serves to `.claude/settings.json`. The marketplace is read as Claude Code reads it: its GitHub
  `repo` at its `ref` (sent percent-encoded), the file at its `path`, by default
  `.claude-plugin/marketplace.json`, and the plugin from its npm `registry` when the entry names
  one, which must be an `https` URL (`--registry=<url>`); a `path` with an empty, `.` or `..`
  segment, and any other key of the marketplace source or the npm source, print `UNKNOWN`, since
  either may move what is installed. A marketplace or npm source value that ends in a newline or
  holds a NUL, and a key that is empty or that the shell's read takes to nothing, print `UNKNOWN`
  too. The marketplace's `version` is the spec npm installs from, and
  only a registry spec names a release: npm's own parser (the npm-package-arg npm ships) must call
  it a range, an exact version or a dist-tag. Any other spec (a directory, a git repository, a
  tarball URL, an alias) prints `UNKNOWN` before npm fetches it, since npm builds it from its
  source and runs its `prepare` script even under `--ignore-scripts`. The version is the one npm
  itself takes on this box: the gate runs `npm pack @sjawhar/claude-envoy@<range> --dry-run
  --ignore-scripts --json` in a directory with no `package.json` or `.npmrc` of a project, so npm
  applies every rule of its own pick under the box's npm configuration (the dist-tag its `tag`
  setting names, `before` and, on npm 11, `min-release-age`, deprecation, and the engines of the
  node and npm it runs on), and the gate judges the one version npm answers. The dry run fetches
  the package into npm's cache and writes nothing else. An answer that is not one package named
  `@sjawhar/claude-envoy` prints `UNKNOWN`.
  Each version must be an exact release version and is judged by the commit of its release tag,
  `pi-envoy-v<version>` or `claude-envoy-v<version>`. A settings file that enables no
  `claude-envoy@legion-plugins` prints `SKIPPED`. A pi-envoy in `~/.omp/plugins` or a profile's
  plugin tree that is not the dotfiles' copy, a claude-envoy recorded in `~/.claude` or another
  `CLAUDE_CONFIG_DIR`, a link that does not resolve, a directory the gate may not search, a
  marketplace entry it cannot read, a marketplace that names claude-envoy twice, and a profile,
  `HOME`, dotfiles directory or `CLAUDE_CONFIG_DIR` whose name is not UTF-8 print `UNKNOWN`. The
  Python reader receives path questions and program arguments over its pipe. The gate still
  passes paths to `jq` on the command line. A launcher that reads arguments as text, such as a
  mise shim, can change a non-UTF-8 path passed to `jq` or the Python reader's script path at
  startup. A session started before a pin moved still runs the plugin it loaded: the gate reads
  pins and installs, not processes.

It prints a line per pin or surface (`PASS`, `GATE SHUT`, `UNKNOWN`, `SKIPPED`, `VM HUB` or
`NO VM HUB`) and the verdict on the last: `GATE OPEN` (exit 0) only when every pin it read passed
and it read at least one, `GATE SHUT` (exit 1), or `UNKNOWN` (exit 3) for a pin, file, package,
version or comparison it could not read. Every text it reads from outside it (an image, the
deployment's files and archive, a marketplace, npm, the dotfiles, an error a command printed) is
printed with its control characters written as `\x<hh>`, so none can start or rewrite a line of
the gate's own. A usage error, a missing `--deployment`, both modes, or a `--dotfiles` without
`--clients` among them, exits 2 and reads nothing. It needs `gh` with read access to both
repositories, docker with buildx able to read each pin's registry, `jq`, python3 with PyYAML and,
for `--clients`, `npm`. Make each registry login into a `DOCKER_CONFIG` of your own, so the shared
one is untouched: for ghcr.io, a token holding `read:packages`, such as `gh auth token`, given to
`docker login ghcr.io -u x --password-stdin`; for the Artifact Registry images
(`<region>-docker.pkg.dev`), a Google login that may read them, in the same `DOCKER_CONFIG`, for
example `gcloud auth
print-access-token | docker login <region>-docker.pkg.dev -u oauth2accesstoken --password-stdin`,
or `gcloud auth configure-docker <region>-docker.pkg.dev` run with that `DOCKER_CONFIG` set, which
makes docker ask `docker-credential-gcloud` for each pull. With only the ghcr.io login, every
Artifact Registry image prints `UNKNOWN`. The VM hub, the images' clients and the developer box
are read by `lib/daemon-release-gate-read-vm-hub.sh`, `lib/daemon-release-gate-read-image-clients.sh`
and `lib/daemon-release-gate-read-developer-box.sh`, which the gate sources.

`daemon-release-gate.test.sh` proves every verdict behind a fake `gh`, a fake `docker` that
answers a single image and an index the way the real one does and runs an image's files, and a
fake `npm`. Its fakes, fixture builders and assertion helpers are in
`lib/daemon-release-gate-harness.sh`, and its scenarios of the daemon leg, the listener pins, the
VM hub, the images' clients, the developer box, its versions, a project's fields and the reads
that come back short in `lib/daemon-release-gate-cases-<group>.sh`, one file a group. Each run of
the test runs one group, in a process of its own (`lib/daemon-release-gate-group.sh`), and prints
its output as it runs, then the group's line with the seconds it took. From `packages/envoy`:

```bash
bash scripts/daemon-release-gate.test.sh <group>     # one group alone
bash scripts/daemon-release-gate.test.sh --groups    # the group names, one a line, longest first
bash scripts/daemon-release-gate.test.sh --real-npm  # npm's node and CLI paths, one per line
failed=0; for g in $(bash scripts/daemon-release-gate.test.sh --groups); do bash scripts/daemon-release-gate.test.sh "$g" || failed=1; done; [ "$failed" = 0 ]
```

The groups are `versions`, `listeners`, `developer-box-surfaces`, `developer-box-records`,
`developer-box`, `short-reads`, `short-reads-clients`, `vm-hub-archive`, `image-clients`,
`image-clients-pins`, `vm-hub`, `daemons` and `project-fields`. With no argument or an unknown
argument, the test exits 2 before setup. Listing or running groups also exits 2 if the list and
the case files under `lib/` name different groups.
The `envoy-go-checks` job (`.github/workflows/ci-job-envoy-go-checks.yaml`) runs `--real-npm`
once and exports the two paths as `DAEMON_RELEASE_GATE_TEST_REAL_NPM` before queuing the groups.
When the variable is unset, a group finds the paths itself before its first `--clients` run.
A group with no `--clients` run does not use npm. Two controls run in CI. A copy of the gate whose
VM leg reads an absent `listenerImage` as no hub, and one that reads pi-envoy alone in an image,
must each open on the fixture that exists to catch it.

## legacy-subjects-gate.sh

Says whether any reader or writer of the bus still uses the old form of a name the project rename
moved: an issue event named by its key alone (`notifications.dispatch.issue.ACME-12.…`), an agent's
or a role's name with no project (`notifications.agent.<session>`, `notifications.role.<role>`), a
kept lane with no project, and a failed-delivery report of one. It is the reading a pull request
quotes before it refuses the old form and deletes the code that reads both forms. One reading
cannot show that nothing moved, so the gate is read twice, the second no sooner than 180 s after
the first, so each listener's counter line at the second is newer than the one the first read:

```bash
packages/envoy/scripts/legacy-subjects-gate.sh --context <kube-context> --record first.json [--listener <machine>=<url>]... [--bus-alias <nats-urls>]...
# at or after the time the first run names:
packages/envoy/scripts/legacy-subjects-gate.sh --context <kube-context> --record second.json --since first.json [--listener <machine>=<url>]... [--bus-alias <nats-urls>]... \
  --deployment <owner/repo> --new-form-commit <commit> --hub-statefulset <name> [--hub-server <name>]... \
  --publisher <identity>=<pin key>... [--broker <namespace>/<deployment>]
# once the second reading prints (a1), (a2), (a3) and (b) true and (c) false:
packages/envoy/scripts/legacy-subjects-purge.sh --context <kube-context> --reading second.json
# then a new pair of readings, which opens only when (c) is true too
```

A listener outside the cluster is read over `https`; `--insecure` takes an `http://` URL, whose
answer anyone on the way could read or change. `--bus-alias <nats-urls>` names another `NATS_URLS`
that reaches the same NATS servers as the listener Deployment's: a listener container that dials
it is read as one of the bus's. When Service `envoy-hub`, which `envoy-listener` dials, selects a
hub's pods in the cluster, the hub's own Service `envoy-nats` reaches the same servers, and the
hub's session listener `envoy-nats-listener` dials that one, so a reading of such a cluster names
it: `--bus-alias nats://envoy-nats.envoy.svc.cluster.local:4222`. Give the same `--bus-alias` at
both readings: a listener the first reading read and the second skips prints `UNKNOWN`. Once the
hub is not static, `--token-file <path>` names where the listener Deployment mounts its projected
NATS token, which the Job then connects with in place of the seed, and `--inbox-prefix <prefix>`
the inbox prefix the listener identity's grant subscribes, which every `nats` call of the Job then
takes.

### The five facts

The second reading opens only when the fleet is clean (below) and five facts read true. Each is
printed on lines that name it first, `(a1) the pins`, `(a2) the running clients`,
`(a3) the publishers`, `(b) the consumers`, `(c) the stream`, and kept in the record's `facts` as
`true`, `false` or `unknown`; a fact the gate cannot read, and a census that enumerated nothing, is
`unknown`, never `true`.

- **(a1) The pins**, for the clients that start later: `daemon-release-gate.sh --deployment
  <owner/repo> --clients [--dotfiles <dir>] <commit>`, run beside the gate, where `<commit>` is
  `--new-form-commit`, the full commit from which every client writes only new-form names. It is
  true when that gate prints `GATE OPEN` having read at least one pin, false on any of its
  `GATE SHUT` lines, and unknown otherwise.
- **(a2) The running clients**: every connection of every hub server, read with
  `$SYS.REQ.SERVER.PING.CONNZ`, page by page, each from the last connection of the page before,
  from a Job of its own (`lib/legacy-subjects-gate-census.sh`) as the `legacy-cutover` user, under
  a connection name the reading draws and leaves out. Each server answers for the account that
  user sits in, the clients' own (`$G` on a hub with no private project). Every server
  `--hub-statefulset` names (its pods, `<name>-<ordinal>`, as each server names itself) and every
  `--hub-server` must answer every page, and no other server may. Each connection must end its
  name with its build, or with its build and then `privacy-required`, which a listener in required
  privacy mode keeps last: `legion@<commit>`, judged by GitHub's compare of `--new-form-commit`
  with that commit, or `@sjawhar/<plugin>@<version>`, judged by its release tag
  (`pi-envoy-v<version>`; `claude-envoy-v<version>` for claude-envoy and codex-envoy). A build
  behind or beside the commit makes it false; a connection that names no build, a server that does
  not answer, a census that moved between its pages (a count that changed, or a page that does not
  begin with the connection the page before ended on, which a connection closing below the pages
  read shifts at an unchanged count) and one with no connection but its own make it unknown. It
  never reads port 8222.
- **(a3) The publishers**: every user of the hub that may publish a notification subject runs a
  listener pin at or after `--new-form-commit`. The users are read from the hub's `auth.conf`, the
  key of the one ConfigMap the `--hub-statefulset`'s pods mount that holds it, in the shape
  `infra/core`'s `Authorization.Render` writes, each line read whole
  (`lib/legacy-subjects-gate-publishers.jq`): each user, by its `# <name>` line, whose publish allow
  list can match a notification subject (`notifications.>`, `notifications.<x>.>`, `*.>`, `>`) or
  that has none, which allows every subject, unless one deny entry matches every notification
  subject. A line that only begins as one of Render's, which nats-server can read on past its
  value (`no_auth_user: "U…"; accounts { … }`), and a user's object with a key Render does not write
  (`pub` beside `publish`, say) or written otherwise than Render writes it (a key twice, or
  escaped) are another shape. Behind an auth callout, each entry of the auth service's
  `BROKER_NATS_SERVICES`, read from the Deployment `--broker` names once it has settled on its spec
  (its controller has seen its generation, every replica is of that spec and available, and none
  is terminating where the cluster counts those), is one too when
  `lib/legacy-subjects-gate-callout-publishers.json` marks its kind as publishing, by the name the
  service gives its user (`<kind>/<machine id>`). That list classifies every kind config declares,
  and a session's token; natscallout's
  `TestTheGateCountsEveryCalloutKindWhoseGrantPublishesANotificationSubject` holds it to those kinds
  and to the grants the service answers (`dispatch`, `edge-listener`, `listener` and
  `webhook-listener` publish today). Nothing the gate reads links a user to the stack that runs it,
  so the operator maps each
  with `--publisher <identity>=<pin key>`, repeated for a user more than one process runs, to a key
  of `daemon-release-gate.sh --listeners`, run beside the gate: `envoy` (the VM hub's listener),
  `envoy-cluster`, `dispatch` (Dispatch's listener) or `dispatch-server`. An edge listener's entry
  (`edge-listener/<machine id>`) maps to `envoy-cluster`: the deployment names the edge listener's
  replicas as that stack's. No edge listener runs yet, so until that stack runs one on a pin
  `--listeners` reads, the mapping is the operator's claim. It is true when every such user is
  mapped and every key it maps to printed `PASS`; a key that printed `GATE SHUT` makes it false; a
  user no `--publisher` maps, a key with no `PASS`, a `--hub-server` (whose users cannot be read),
  an `auth.conf` of another shape, a callout with no `--broker`, whose Deployment cannot be read,
  is rolling out or sets the variable through `valueFrom`, or whose auth service admits an entry
  of a kind the list does not classify, and no such user at all make it unknown, never a pass. The
  record keeps each `--publisher` as given, with its key's verdict (`facts.publishers`). The
  operator's account needs `get` of the ConfigMaps the StatefulSet mounts in `envoy` and, with
  `--broker`, of that Deployment in its namespace; a read it is refused is `UNKNOWN`, naming
  kubectl's answer, and the reading exits 3, the gate's `UNKNOWN`, never 2, which stays the usage
  error that reads nothing and writes no record. A user is judged by the pin it is mapped to, not
  by the build its connections run: a process outside the pins that holds a mapped user's
  credential is seen only by (a2), while it is connected. `lib/legacy-subjects-gate-publishers.jq`
  includes no module and calls builtins alone: jq 1.8.2 fails an assertion (`src/compile.c`,
  `expand_call_arglist`) when a function of an included module calls one its own module included,
  so its readers answer what they read as read and the judge writes it out.
- **(b) The consumers**: each consumer of the stream has acknowledged the newest message of the
  old-form subjects its filters match: its ack floor's stream sequence equal to that message's
  holds, since the floor's own message is acknowledged, and one below it shuts. It is unknown for
  every read the surface lines call unread: the NATS reads' log cut short, a consumer list not read
  whole, a consumer the server could not read (`missing`), fewer distinct consumers than the
  server counts, an empty list, a list with no Legion daemon's consumer, the stream's subjects not
  read whole or a read of the issue or agent family that saw nothing, and an old-form subject whose
  last message was not read. `legacy-subjects-purge.sh` purges on this fact and reads no consumer
  itself, so a consumer (b) did not read is one whose messages a purge would take unacknowledged.
- **(c) The stream** holds no old-form message, under any of the four families; unknown when the
  log is cut short, the subjects were not read whole, or a read of the issue or agent family saw
  nothing.

Every Envoy client names its build after its connection name: the listener, Dispatch and the
broker by the commit the envoy image stamps (`internal/buildversion`), the listener of the release
tarball by the commit its release build stamps the same way, the daemon by the commit
`legion version` prints, and pi-envoy and claude-envoy by the `dist/build-commit` stamp the
worker image writes beside their bundles, else a release's version.

**What the five facts do not cover.** The 72-hour wait they replace saw any client that used an
old form while the stream kept its messages, connected at the reading or not. The facts see a
client only while a pin names its build, (a1) for the clients `daemon-release-gate.sh --clients`
reads and (a3) for the listener pin each user of the hub that may publish is mapped to, or while it
is connected as the census runs (a2); between the two readings the listeners' counters and the
stream's old-form messages see one that writes. So no reading sees a client at an older build that
no pin names, or older than the pin it is judged by, and that is not connected from the first
reading to the census: a session started with a custom `--image`, a session parked or on a machine
that is off, a session on a developer box other than the one `--clients` reads, or an Envoy
listener outside the pins that connects as a mapped user. The span between the readings bounds it:
the longer it is, the more such clients come back and write while it runs, and nothing here sets it
longer than the 180 s above. What such a client meets when it comes back,
read from the code at this commit and from what the switch is to do (refuse the old form and
delete the code that reads both):

- **A session plugin** (pi-envoy, claude-envoy, codex-envoy) publishes no notification subject
  itself: its NATS grant publishes reply inboxes and its own agent-stream frames alone
  (`natsgrant`'s `session`), and every message, interest and role claim it gives goes through the
  listener's routes (`/v1/messages/send`, `/v1/messages/publish`, the registration). Until the
  switch the listener takes an old form and counts it. After it, the listener refuses it with
  `400 legacy_subject`, naming the new form: the call fails where the plugin sees it, nothing is
  stored, and an interest it cannot register delivers it nothing.
- **An Envoy listener at an older build** writes a session's agent subject in the old form itself,
  for the messages it builds for a session (`contracts.LegacyAgentSubject` in `cmd/listener`'s
  `role_lane.go`, `confirmed.go`, `role_keep.go` and `role_takeover.go` at this commit), straight
  to the stream, which its grant (`notifications.>`) and the stream's subjects let it store. Until
  the switch every reader takes both forms. After it no session consumer filters the old form, so
  such a message is stored, acknowledged to the listener and never delivered: lost, with no error
  to anyone. Its durable `listener-<machine>` on the stream (`listener-<machine>~<random>` in the
  fresh naming mode) names it to a reading (`UNKNOWN`) until the durable lapses, 7 days after the
  listener last used it (`cmd/listener/durable.go`).
  (a3) holds the user it connects as to a listener pin, so a listener the pins run is behind only
  when that pin is, and then the gate shuts; one run outside the pins under that user is not seen.
- **A session whose consumer is gone** (deregistered, swept, or unpulled past its inactive
  threshold, an hour or more, `bus.InactiveThresholdFor`) is no consumer (b) reads. When it
  registers again its consumer starts after its resume record's floor and takes what the stream
  stored for it since, in both forms until the switch (`bus.SessionConsumers`' `create`). The purge
  takes every old-form message up to the reading's last one, read by such a session or not, where
  the wait left them until they aged out. So a session whose consumer went while it was away and
  that comes back between the purge and the switch never gets the old-form messages sent to it
  before the producers moved. After the switch its consumer filters the new form alone, so it would
  not get them then either.
- **A restore of the stream** is no client, and no fact reads one. A restore makes the stream an
  archive holds, its messages and its consumers as they were when the archive was taken, and
  nats-server refuses one while a stream of that name exists (v2.15.1's `jsStreamRestoreRequest`
  and `jsClusteredStreamRestoreRequest`), so it follows a delete of the stream. The clustered hub's
  move user may make both, as an operator's act: its grant holds the stream's delete, the restore
  request and the subjects the archive's chunks go to (`$JS.API.STREAM.DELETE.*`,
  `$JS.API.STREAM.RESTORE.*`, `$JS.SNAPSHOT.RESTORE.>`; `prodRenderMoveDestination` in
  `infra/gcp/production_render_test.go`, as `infra/gcp/testdata/production-render.golden` renders
  it), and no other user that render writes may publish the restore request. The same grant's
  `$JS.API.STREAM.UPDATE.*` can instead name a copy restored under another name among the stream's
  sources, and the stream stores what it sources under each message's own subject (nats-server
  refuses an update of a stream's mirror, not of its sources). An archive taken before the purge
  holds the old-form messages the purge took, and a restore keeps the stream's `envoy_stream_id`,
  which lives in its configuration (`bus.StreamIDMetadataKey`). So a restore of such an archive
  after the second reading that read (c) clean puts old-form messages back on
  `ENVOY_NOTIFICATIONS`, and only a new reading would see them: the operator restores no such
  archive, under any name, between that reading and the switch. Until the switch every reader
  takes both forms. After it a consumer the listener sets filters the new form alone and delivers
  no restored old-form message, which stays stored; a consumer the archive brings back keeps the
  filters it had then, both forms, until the listener sets them again (`bus.SessionConsumers`'
  `Ensure` and `UpdateFilter`).

(a3) also reads the users the hub and its auth service are given, not the ones their running
processes hold. A hub server loads `auth.conf` from the ConfigMap only once the kubelet updates the
mounted file and the chart's config reloader reloads the server. The hub's pod template carries no
checksum of the ConfigMap (`configChecksumAnnotation: false` in `infra/gcp/clusteredhub_kube.go`),
so a change to it rolls no pod, and the StatefulSet reads settled while a server still admits a
user the ConfigMap has dropped. In the same way, on a cluster that does not count terminating pods
(`status.terminatingReplicas`), an auth service whose old pod is still stopping reads settled,
and that pod can answer the callout by its old list until it stops. A user dropped in such a span
that still connects at an older build is seen only by (a2), while it is connected.

**The `legacy-cutover` user.** The census and the purge run as one temporary static NATS user of
the hub, which the deployment adds for the cutover and removes before any project is private (a
hub with a private project refuses every static client user). It publishes exactly
`$SYS.REQ.SERVER.PING.CONNZ`, `$JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS`,
`$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS`, `$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS` and
`$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS`, and subscribes `_INBOX_legacy_cutover.>` alone.
Its Jobs run in `envoy` as the ServiceAccount `legacy-cutover`, mount its nkey seed through the
SecretProviderClass `legacy-cutover-nats-seed` as the file `nats-seed`, and take the inbox prefix
`_INBOX_legacy_cutover`. The deployment grants that ServiceAccount alone the read of the seed, and
no developer box's own identity reads it, but any principal that may create pods in `envoy` can
start one as that ServiceAccount with that class mounted, as these Jobs do, and read the seed:
the gate's operator already holds that role. So while the deployment keeps the user, the boundary
around its grant, the purge of `ENVOY_NOTIFICATIONS` among it, is who may create pods in `envoy`,
the boundary the listener's own seed has.

### legacy-subjects-purge.sh

`legacy-subjects-purge.sh --context <kube-context> --reading <record>` makes fact (c) true in place
of waiting out the stream's retention. It refuses (`REFUSED`, exit 1), calling nothing, unless the
record is a second reading of that cluster whose (a1), (a2), (a3) and (b) are `true`. It then runs
one Job as the `legacy-cutover` user (`lib/legacy-subjects-purge-nats.sh`) that purges nothing when the
stream is not the reading's (its `envoy_stream_id`), when its subjects cannot be read whole, or when
an old-form subject holds a message after the newest one the reading found; otherwise it purges
each old-form subject by itself (`$JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS` with that literal
subject as the filter, so no new-form message goes, and the sequence after the newest old-form
message the reading found as its `seq`, so an old-form message published after the Job's check
stays) and reads the subjects back. It prints a `PURGED` line per subject and `PURGED` (exit 0)
when the read-back holds no old-form subject, or `UNKNOWN` (exit 3). Its Job is created, deleted
and read back as the gate's are, labelled `created-by: legacy-subjects-purge`.
`legacy-subjects-purge.test.sh` proves each verdict against a fake `nats` that keeps the stream's
messages, so each case reads what the stream holds after the driver ran; CI runs it beside the
gate's test.

### What the gate reads

What it reads, all of it read-only:

- **Every listener's counter**: `envoy_listener_legacy_subjects_total` (every label set: `interest`
  for a topic a registration named, `role` for a role a claim named, `role_read` for a valid role a
  publish, the role lane or `GET /v1/roles/<role>` named) and the start-time gauge
  `envoy_listener_start_time_seconds`, whose one label, `machine`, is the listener's
  `ENVOY_MACHINE_ID`. The listeners in the cluster are found by what they run, not by name: every
  container, in any namespace, of an image whose path ends `legion/envoy` that runs the image's own
  entrypoint (`envoy-listener`), on the bus the reading is about: the `NATS_URLS` of the
  `envoy-listener` Deployment, or a `NATS_URLS` named with `--bus-alias`. A listener container on
  another bus (a load-test stack's, on its own NATS) is named (`SKIP`), with its machine and its
  `NATS_URLS` (any user, password or token in it masked: `user:***@`, `***@`), and not read. Each
  is read from its pod's log: a listener logs the two metrics, as `/metrics` serves them, on a
  `listener legacy subjects` line every minute, and the gate takes the newest of the last five
  minutes, which must be at most three minutes older than
  the reading. The log and not `/metrics`, because the operator may read every listener pod's log
  and may not reach Dispatch's listener's `/metrics`: the API server's pod proxy is refused in
  namespace `dispatch`, and that listener's NetworkPolicy admits its port from Dispatch's own pods
  alone. A listener outside the cluster, such as a VM hub's, is named with
  `--listener <machine>=<url>`, the machine being its `ENVOY_MACHINE_ID`, and read at
  `<url>/metrics`. Each reading is held to the machine it was read as: an outside listener's gauge
  must name the machine the operator gave, and a pod's must name its container's
  `ENVOY_MACHINE_ID` when it names one, so a URL serving another listener prints `UNKNOWN` rather
  than counting for that machine. Every listener with its durable on the bus (`listener-<machine>`),
  bound now or not, must be one of those: one that is not prints `UNKNOWN` by name, so a listener
  nobody named, or one offline, asleep or restarting at the reading, is never left out of the count
  while its durable lasts (7 days unbound); the line says to name it with `--listener` if it runs
  outside the cluster, or its `NATS_URLS` with `--bus-alias` if it runs in the cluster and dials the
  bus by another address. In the fresh naming mode (`ENVOY_CONSUMER_NAMES=fresh`) the durable is
  `listener-<machine>~<random>`, and the gate reads its machine from its metadata `envoy.logical`,
  which names the durable `listener-<machine>`, never from the name past its `~`; a fresh name
  whose `envoy.logical` is missing or names another durable than the one before its last `~` prints
  `UNKNOWN` by its name, since no listener takes such a consumer. A Legion daemon's
  `legion-go-<project>-dispatch` is read the same way under a fresh name. A listener container on
  another bus that serves as the machine of a listener the reading read prints `UNKNOWN`, naming
  both: that machine's durable can be either's, so the one read does not show what the other
  counted. So does one whose `ENVOY_MACHINE_ID` is no
  literal value (set through `valueFrom` or `envFrom`, holding a `$(VAR)` reference Kubernetes
  expands, or not set), whose machine the gate cannot read; set it as a literal value. A literal
  machine is read trimmed of white space, as the listener reads it. A listener container that lists
  `ENVOY_MACHINE_ID` or `NATS_URLS` more than once prints `UNKNOWN`, naming every value: the
  kubelet takes the last entry of a name, and the gate would read the first.
- **Over NATS**, from a one-off Job in namespace `envoy` that connects as the in-cluster listener
  does (`lib/legacy-subjects-gate-nats.sh`): who the server says the connection is
  (`$SYS.REQ.USER.INFO`, which the in-cluster listener's static grant refuses, so the gate then
  names the credential: the seed's nkey user, or the token's subject); the stream's info; every
  consumer of the stream (`$JS.API.CONSUMER.LIST`, which the listener's grant holds, where `nats
  consumer ls` asks `CONSUMER.NAMES`, which it does not); the stream's subjects under
  `notifications.dispatch.issue.>`, `notifications.agent.>`,
  `notifications.envoy.exceptions.notifications.agent.>` and `notifications.envoy.kept.>`; the
  last message of each of those subjects in an old form (`$JS.API.STREAM.MSG.GET` by
  `last_by_subj`: its subject, stream sequence and time alone, never its content; at most 1000 of
  them, the rest counted, since they only name the newest old-form message and decide no verdict);
  and every record of the interest store `envoy_interests`. A list longer than one answer is read
  page by page, each page from the last item of the page before, and a refused or empty answer
  ends that list's reads at once.

The first reading shuts on no old-form name. The stream keeps the old-form messages published
before every producer moved, and interest records and consumer filters may still be in an old
form, so the first reading names each it finds (`FOUND`) and records the stream's last sequence,
the newest old-form message and every old-form counter. The second reading shuts on any old-form
message the stream still holds (one published after the first reading's last stream sequence named
apart); a listener whose count rose
under any kind; a consumer one of whose filters only an old-form name matches and whose new form
the same consumer does not also filter under every project its names carry (a Legion daemon's
`legion-go-<project>-<kind>` or any other; a session consumer filters both forms of its topics
until the old form is refused, so its old filter loses nothing; a new form under one project,
beside an old filter whose names carry any, covers that project alone); an interest record holding
an old-form topic other than its session's own agent subject, which the listener writes into every
record itself until the old form is
refused; a reading named with `--since` that shut the gate; less than 180 s between the two, or a
listener whose counter line is no newer than the one the first reading read; and a fact read false.
The old form is the gate's own
rule (`lib/legacy-subjects-gate-forms.jq`, `old_form`, which the gate also hands the Job to choose
the subjects whose last message it reads), so the gate stays right once the code that reads both
forms is deleted. It takes as old a filter that matches some old-form name of a family the rename
moved and no new-form name of it, even where it names no key: `notifications.dispatch.issue.*.comment.created`
has the old form's length, one token short of every new-form issue event's name, so it hears the
old form alone; the listener's counter takes it as old too (`contracts.LegacyIssueFilter`). A filter
that reaches a family through a wildcard in the family's own tokens
(`notifications.dispatch.*.*.comment.created`, `notifications.*.reviewer`, `*.role.reviewer`,
`notifications.envoy.kept.*.x`) is held to the same rule; the counter holds an issue filter to it,
and is narrower on the agent, role and kept families' wildcards.

What it cannot see prints `UNKNOWN`, never `GATE OPEN`: a surface it could not read or that
answered nothing (no listener, no Legion daemon consumer, no issue or agent subject on the stream,
no interest record, which a production bus always holds), a refused read named by its request, a
list whose pages do not join (the server's count changed between them, a page does not start at
the last item of the one before, or fewer distinct items were read than the server counts), an
answer that is no JSON object, a listener that is not running or whose newest counter line is
stale, a build that logs or serves no old-form counter, a reading whose start-time gauge names
another machine than the one read (or none, outside the cluster), a listener that restarted between
the readings (its pod's restart count or its start-time gauge moved, or it is a new pod), a
listener of the first reading that is gone, a listener on another bus that serves as the machine of
a listener read or whose `ENVOY_MACHINE_ID` is no literal value, a start-time gauge served at one
reading only, a record that cannot be written,
and at the second reading: a first reading that did not read every surface, a stream that is not the
one the first reading read (its `envoy_stream_id` changed), readings further apart than a
listener's durable outlives its listener, and a fact it could not read. A listener read at two
readings is compared only while both readings show it is the one process. A judgement that fails
on what it was given prints `UNKNOWN` and writes its record too.

The Job takes the ServiceAccount, the NATS URL, and the NATS seed file (or, with `--token-file`,
the projected token) and the volume holding it from the listener Deployment `envoy/envoy-listener`
as deployed, runs the nats-box image the deployment pins for its own NATS Jobs as nobody (65534)
with every capability dropped, no Kubernetes API token mounted and a scratch directory in memory,
with `backoffLimit: 0`, `activeDeadlineSeconds: 300`, `ttlSecondsAfterFinished: 600`, and labels
`created-by: legacy-subjects-gate` and `owner: <your login>` (`unknown` for a uid with no name).
The gate reads the Job's log, deletes it and reads back that no Job or pod of its name is left;
one it could not delete prints `UNKNOWN` with the command that deletes it, and one it could not
create is never deleted. The Job's log holds what the gate judges and no more: of an interest
record, its session id and its topics, never its directory, machine or title; of a stored message,
its subject, stream sequence and time; of a seed `nsc` could not read, a fixed line. The cluster
keeps that log in its logging backend after the Job is deleted, as it keeps the listener's own,
which already logs every topic it delivers, so the Job adds no kind of text the namespace does not
log.

It prints `IDENTITY` (whom the NATS reads ran as), `READ`, `SKIP` (a listener container on another
bus, with its machine), `PASS`, `FOUND` (an old-form name a first reading found), `GATE SHUT` or
`UNKNOWN` per surface, the Job's creation and deletion, and the
verdict alone on the last line; no line of a reading prints a URL's user, password or token
(`user:***@`, `***@` in its place), whether a `NATS_URLS` or a `nats` error naming its server holds
it. The last line is `GATE OPEN` (exit 0) at a clean second reading, `GATE SHUT` (exit
1), `UNKNOWN` (exit 3), and at a first reading that read every surface `FIRST READING`, naming its
`FOUND` count, the stream sequence the second reading reads after, and when to read again (exit 4).
It writes the reading to `--record` in every case, as a new file in a directory that exists when
the gate starts: a file made at that path meanwhile is left as it is, and the reading prints
`UNKNOWN`. A second reading that opened is a first reading for the next one. A usage error exits
2 and reads nothing. It
needs `kubectl` signed in to the cluster as an account that may list pods in every namespace, read
the logs of the listener pods in each namespace that runs one, read the listener Deployment, and
create, read, read the logs of and delete Jobs and pods in `envoy` (a developer box's account: list
through its `container.viewer` role, the rest through its `edit` role in `envoy` and its `pods/log`
read in `dispatch`), plus `jq`, `curl` and `base64`; at a second reading, `gh` (read access to
cybermonklabs/legion), read of the hub StatefulSet and of the ConfigMaps its pods mount in `envoy`,
with `--broker` read of that Deployment in its namespace, and what `daemon-release-gate.sh` needs.

`legacy-subjects-gate.test.sh` proves every verdict behind a fake `kubectl`, a fake `curl`, a fake
`gh` and a fake `daemon-release-gate.sh`, with each Job's log written in its own format, runs the
Job's own script under `sh` behind a fake `nats`, and holds the old-form rule row by row. Each run
of the test runs one group of its cases, `readings`, `facts`, `publishers` or `rules`, with the same
command shape as `daemon-release-gate.test.sh` (`<group>`, `--groups`, exit 2 for none or an unknown
one, and for any run while a `group_<name>` function of the file is one the list does not name),
and the loop that runs every group, each alone, is
`failed=0; for g in $(bash scripts/legacy-subjects-gate.test.sh --groups); do bash scripts/legacy-subjects-gate.test.sh "$g" || failed=1; done; [ "$failed" = 0 ]`.
CI runs it as `//packages/envoy/scripts:legacy_subjects_gate_test` in the `envoy-go-checks` job
of `.github/workflows/ci.yaml`, where harness.sh runs each group that `--groups` prints, over two
shards.

## Measuring search on a copy of the corpus

Three scripts measure a change to Dispatch search against the real corpus rather than a seeded
one. The copy is production data: it stays on the machine that restored it.

`corpus-copy.sh` restores the newest nightly dump into a Postgres container of its own and prints
its `DATABASE_URL`. The bucket the dumps land in is the deployment's, so it is a required input:

```bash
DISPATCH_BACKUP_BUCKET=<bucket> packages/envoy/scripts/corpus-copy.sh
```

It downloads the dump under `DISPATCH_CORPUS_DIR` (default `$TMPDIR` or `/tmp`) and deletes it once
it is restored, whether or not the restore succeeded. `DISPATCH_CORPUS_CONTAINER` (default
`dispatch-corpus-pg`), `DISPATCH_CORPUS_PORT` (default `55433`, on `127.0.0.1`) and
`DISPATCH_CORPUS_DATABASE` (default `dispatch_corpus`) name the copy. Run again while the container
holds the database, it prints the URL and restores nothing; `docker rm -f -v <container>` deletes the
copy and its data volume.
A stopped corpus container created without `pg_textsearch.compress_segments=off` is not started.
Choose another `DISPATCH_CORPUS_CONTAINER` and port to restore a new copy without deleting the old one.
`corpus-copy.test.sh` checks both paths with stand-in storage and Docker commands.
CI runs it as `//packages/envoy/scripts:corpus_copy_test`.

`corpus-copy.sh` restores the dump with `restore-dispatch-dump.sh <dump-file> [database-name]`,
which restores one dump on any server: into a database of its own on the server
`DISPATCH_ADMIN_URL` names (default: `dispatch-pg`'s), after which it prints that database's
`DATABASE_URL`. The printed URL leaves out any password `DISPATCH_ADMIN_URL` carries, which its
operator already holds, and keeps the default's fixed dev password `dispatch`.

`search-smoke.sh` prints what a searcher sees for each query in a file
(`search-smoke-queries.txt` is one): it starts `envoy-dispatch` against the copy, built from this
checkout or named with `--binary`, and prints each answer as one line of totals, a `took_ms` line,
and one `pos kind owner id snippet` line per hit. Two builds' runs diff, which is the before and
after of a ranking change. The server runs with a throwaway `HOME`, a made-up agent token and a
trusted identity header, so it reads no operator configuration and holds no credential, and with
NATS off. It migrates the database it is given, as every start does, so point it only at a copy.

```bash
DATABASE_URL=<copy> packages/envoy/scripts/search-smoke.sh \
  --queries packages/envoy/scripts/search-smoke-queries.txt [--binary <envoy-dispatch>] [--limit 20] [--offset 0]
```

`search-latency-compare.sh` compares a base checkout (usually `main`) with this one on the same
copy: it runs `TestSearchLatencyOnCorpus` from each, alternately, for five rounds by default, prints
every run's p50 and p95, and exits 1 when this checkout's median p95 is more than 10% above the
base's. A copy answers in whatever time the machine and its load allow, so the bound is relative,
never a fixed number of milliseconds.

```bash
DISPATCH_BENCH_DATABASE_URL=<copy> packages/envoy/scripts/search-latency-compare.sh <base-checkout> [rounds]
```

## build-dispatch-build.sh

Builds one Dispatch build from a commit of this repository into a directory, for the two-build
test (`cmd/dispatch/twobuild_*_test.go`, `go test -tags twobuild`), which runs it beside this tree
on one Postgres and one NATS, and for the browser suite's cross-build run
(`packages/dispatch/e2e/cross-build.multiprocess.e2e.ts`), which drives one build's page against
the other build's server. It extracts `git archive <commit>` into `<dir>/src`, so it makes no
worktree or branch, and builds each part as that commit's own image build does:
`bun install --frozen-lockfile --ignore-scripts`, the contracts' explicit `gen:go` and `build`, `bun run build:web`, the
commit's own `packages/envoy-client/scripts/build-dispatch-cli.sh`, and `go build ./cmd/dispatch`
with `GOTOOLCHAIN=auto` and `-ldflags "-X main.buildCommit=<sha>"`.
The install runs no lifecycle hook; the later commands generate and build their own inputs.
`bun run build:web` is stamped with `DISPATCH_BUILD=<sha>`, so each commit builds the same web app wherever it runs.

```bash
packages/envoy/scripts/build-dispatch-build.sh --previous-release --out "$TMPDIR/dispatch-previous" [--receipt <file>]
packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --out <dir> [--receipt <file>]
packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --web-only [--repo <git-dir>] --out <dir> [--receipt <file>]
```

`--previous-release` builds the newest `legion-envoy-v*` tag that is an ancestor of
`git merge-base HEAD origin/main`, so it needs `origin/main` and the tags fetched. `--commit HEAD`
builds the current branch the same way.
Without `--repo`, the script refuses a commit that is not an ancestor of `HEAD`.
A full build also refuses a commit older than the release `legion-envoy-v30.11.0`, the oldest build either test
can run as the earlier side: that release carries migration 0117, from which two builds share one
database, and migration 20261111210103, after which every project it creates must name a default
assignee (`cmd/dispatch/README.md`, "Database migrations"), serves on a socket handed to it, which
the browser harness holds for it, and knows the one dev sign-in cookie key that run gives both of
its servers.
`<dir>` must be absent or empty, or already hold a complete build of the same commit in the requested mode, which the script leaves as it is.
A full build holds `envoy-dispatch`, `web/` (the web app), `dispatch.js` (the `dispatch` command, run as
`bun dispatch.js`), `pmdoc/testdata/corpus/`, `pmdoc/schema/blocks.json` and `text/testdata/` from
the commit, and `COMMIT`, the full sha, written last.
Point `DISPATCH_PREVIOUS_BUILD` at `<dir>` to run the two-build test.

`--web-only` builds only `web/` and `COMMIT`, without `go`, the server binary, the CLI bundle, or the server floor-release check.
`--repo <git-dir>` requires `--web-only` and archives `--commit` from that repository instead of the checkout, bypassing the ancestor-of-`HEAD` check.
For a shallow scratch repository, fetch the requested SHA into it before running the script.
`COMMIT` marks completion only for the requested mode: web-only can reuse a full build's web output, but a full request refuses web-only output as nonempty and incomplete.

The script's last lines on standard error, its receipt, say that `<dir>` holds the build.
The first says that the script built the commit into `<dir>`, or that `<dir>` already held that build.
Each after it is `sha256sum`'s line, `<sha-256 in hex>  <path from <dir>>`, for one part a later test reads, in this order: `envoy-dispatch`, `dispatch.js`, `web/index.html`, and the entry chunk `web/assets/<name>.js`, the one `<script type="module" crossorigin src="/assets/<name>.js"></script>` that `web/index.html` names.
So a caller that reads only the receipt can compare those parts with another digest of them.
A `--web-only` request lists only `web/index.html` and the entry chunk, also when `<dir>` holds a full build.
A `web/index.html` that names no entry chunk, or more than one, fails the run without a receipt.
`--receipt <file>` first retains a byte-exact snapshot of every immediate regular file in `web/assets/` whose name ends in `.js`, including empty files, in a new `<file>.scripts/` directory under the same base names.
It excludes nested files and non-`.js` assets, and refuses an immediate `.js` symlink or other non-regular member, or an entry outside that immediate population.
Both fresh and reused builds, including `--web-only`, write the snapshot before writing the unchanged receipt lines, each with its newline, to exactly `<file>` and then printing them.
An existing `<file>.scripts`, a failed copy, or an unwritable receipt fails the run without printing a success receipt; the script creates no parent directory.
Without `--receipt` it writes neither a receipt file nor a snapshot, since callers that build in parallel must not share one.
`--resolve` rejects `--receipt`.

`--resolve` in place of `--out <dir>` builds nothing: it makes the same refusals and prints the full
sha the script would build, which CI's `dispatch-two-builds` job (`.github/workflows/ci.yaml`) keys
its cache of the build by before it builds.

```bash
packages/envoy/scripts/build-dispatch-build.sh --previous-release --resolve
```

## build-released-scalar-client.sh

Builds a small scalar introspection client from the source of an actual released Envoy, and with
`--with-broker` that release's broker too.
Run the build and the compiled-process tests on CI or a build Job, not in a shared issue pod.
Give that runner `TMPDIR` on its build storage and a dedicated test Postgres server in `LEGION_TEST_PG_DSN`.
The tests create isolated databases through the broker's existing `storetest` fixture.
They never use a session-store database.

The script takes one of two selections:

- `--previous-release` takes the newest `legion-envoy-v*` tag in the history of
  `git merge-base HEAD origin/main`, through `build-dispatch-build.sh --previous-release --resolve`
  and its ancestry rule.

- `--commit <release-tag-or-sha>` takes an explicit release: a commit that at least one
  `legion-envoy-v*` tag points at.
  It need not be an ancestor of the checkout, so a release that production serves can be tested
  from any candidate.
  The script refuses a commit that no release tag points at.
  Fetch the tag by its exact name first: `git fetch --no-tags origin "refs/tags/<tag>:refs/tags/<tag>"`.

`--resolve` prints the selected commit and builds nothing.
The script extracts the selected module with `git archive`.
It copies the test-only driver from `cmd/cipherd/testdata/released-scalar-client/main.go` into that archive.
`GOWORK=off` keeps the build from substituting this checkout's packages.
The driver links that release's `ciphertoken.New`, `Verifier.Verify` and `Verifier.Lapsed`,
including actual HTTP introspection, OAuth response checks and DPoP verification.
There is no copied decoder, Dispatch build, web build or JavaScript install.
The driver records spent proof IDs and targets in memory rather than accepting every proof.
Its source lives under `testdata`, not in an ordinary Go package, and no CI job runs it.

Run these commands from the repository root on that runner.
Run them once for each release that a production caller of the introspection route serves, and
once for the fixed pre-expansion release `legion-envoy-v35.132.0`.
A production caller's release is the commit its Ready backends' image digests name, read from the
deployment, not a tag name:

```sh
root=$PWD
release=${DEPLOYED_RELEASE:?Set the measured deployed release tag}
export GOCACHE=${GOCACHE:-$TMPDIR/go-build} GOMODCACHE=${GOMODCACHE:-$TMPDIR/go-mod}
git fetch --no-tags origin "refs/tags/$release:refs/tags/$release"
released=$(mktemp -d "$TMPDIR/released-scalar-client.XXXXXX")
captures=$(mktemp -d "$TMPDIR/scalar-captures.XXXXXX")
bash packages/envoy/scripts/build-released-scalar-client.sh --commit "$release" --with-broker --out "$released"
BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?}" BROKER_TEST_RELEASED_CLIENT="$released" \
  BROKER_TEST_SCALAR_CAPTURE_DIR="$captures" \
  go -C packages/envoy test -count=1 -v -parallel=1 -timeout=10m ./cmd/cipherd \
  -run '^(TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer|TestThePreviousScalarProducerResponse)$'
```

A pass prints `--- PASS` for both tests.
`ok`, a compiled binary or `SKIP` is no evidence.
Omit `--with-broker` when only the candidate-broker compatibility test is needed.
With that flag the directory also holds the selected release's real `envoy-broker`.
The output directory must be empty and under `TMPDIR`.
The script removes only its extracted `src` directory.
It defaults unset Go caches to `TMPDIR/go-build` and `TMPDIR/go-mod`.
`COMMIT` and `RELEASE` identify the source linked into the probe and are checked against its output.

The first test starts this tree's compiled broker on an isolated database.
It confirms that the response contains bounded `valid_for`, then sends live and revoked tokens
through the released client's real verifier.
The live row must preserve the session's identity, projects and scope, and the revoked row must
return `not_active`.
A second compiled broker, with the project-access check on, answers three people: one with a future
not-held deadline, one held, and one whose deadline passed.
The released verifier must keep its own behaviour for each: it verifies all three, it reports the
held caller as held, and its own `Lapsed` judges only the passed deadline as lapsed, so no reader
of that release takes it as a fresh admission.
The test logs the candidate binary's VCS revision and modified flag, and the client's version and commit.

The second test starts the released broker on another isolated database and captures four of its
actual scalar answers: live, inactive (a revoked token), held, and a future not-held deadline.
It logs, for each, whether `valid_for` is present, and holds the released verifier to its own
producer's live, held and deadline answers.
A release that omits validity does not thereby satisfy a strict reader.
Read the reported release and commit, and count a skipped test as no evidence.

With `BROKER_TEST_SCALAR_CAPTURE_DIR` set, the tests write each answer they capture to that
directory as JSON: `candidate-live.json` from the first test, and `previous-live.json`,
`previous-inactive.json`, `previous-held.json` and `previous-deadline.json` from the second.
Each holds `producer_release`, `producer_commit`, `candidate_commit`, `shape`, `request`,
`sent_unix` (the measured send time of that request, in seconds), `http_status`,
`validity_present` and the whole decoded `response`.
An answer holds no token, caller credential, proof or key.
Give each release a capture directory of its own.
Never make an old answer by deleting `valid_for` from a current one.
With the variable unset, the tests write nothing.

The probe accepts one JSON object on standard input: `broker_url`, `account_token`,
`key_pkcs8` (base64-encoded PKCS8 DER), and `tokens` (an array of access-token strings).
The Go fixture generates those values and supplies them only through an in-memory stdin pipe.
It creates no credential file and passes no credential in arguments or logs.
Do not save or print this input, or put it in shell arguments.
The executable writes only release stamps, outcome names, nonsecret caller identities and the
release's own `Lapsed` judgment.

### The negative controls of the scalar validity checks

Each control runs one named command against a copy of one source file, which a Go overlay puts in
place of the file, in a scratch directory of its own.
No checkout file changes.
`ENVOY_TEST_GO_OVERLAY` reaches the broker binaries the `cmd/cipherd` tests build
(`internal/cmdtest`), so the tests' own expectations stay as written.
The oauth boundary test takes Go's own `-overlay`.
Define these once, from the repository root on the build runner:

```sh
root=$PWD
# mutate <dir> <source> <old> <new>: write <dir>/<file> with the one copy of <old> replaced by <new>,
# and <dir>/overlay.json naming it. It refuses a source that holds <old> other than once.
mutate() {
  python3 - "$@" <<'PY'
import json, pathlib, sys
out, source, old, new = sys.argv[1:]
text = pathlib.Path(source).read_text()
if text.count(old) != 1:
    sys.exit(f"mutate: {source} holds {text.count(old)} copies of the text to replace, want exactly one")
copy = pathlib.Path(out, pathlib.Path(source).name)
copy.write_text(text.replace(old, new))
pathlib.Path(out, "overlay.json").write_text(json.dumps({"Replace": {source: str(copy)}}))
PY
}
introspect=$root/packages/envoy/internal/cipher/oauth/introspect.go
wire=$root/packages/envoy/internal/cipher/oauthwire/oauthwire.go
scalar_api() {
  BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?}" go -C "$root/packages/envoy" test -count=1 -v -parallel=1 -timeout=10m \
    ./cmd/cipherd -run '^(TestTheBinaryBoundsScalarValidity|TestTheBinaryRevokesOneOfItsOwnAccessTokens)$'
}
boundary() {
  go -C "$root/packages/envoy" test "$@" -count=1 -v ./internal/cipher/oauth \
    -run '^TestALiveAnswerHoldsUntilItsSoonestBoundRoundedDown$'
}
released_live() {
  BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?}" BROKER_TEST_RELEASED_CLIENT="${released:?}" \
    go -C "$root/packages/envoy" test -count=1 -v -parallel=1 -timeout=10m ./cmd/cipherd \
    -run '^TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer$'
}
```

Each control makes its copy, runs its command, which must fail, and removes its directory.
A build, setup or transport failure is not the witness: read the failing assertion's line.
Each command must pass again without the overlay.

```sh
# No validity: the post-check assignment is gone. The live session, machine and personless rows
# carry no valid_for and fail.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$introspect" $'\tanswer.ValidFor = new(validFor(answer, time.Now()))\n' ''
ENVOY_TEST_GO_OVERLAY="$m/overlay.json" scalar_api; echo "exit $?"
rm -rf -- "$m"

# The deadline ignored: validFor drops the not-held deadline bound. The earlier-deadline row keeps
# its exact not_held_until but holds longer than it.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$introspect" $'\tif answer.NotHeldUntil != 0 {\n\t\tleft = min(left, time.Unix(answer.NotHeldUntil, 0).Sub(now))\n\t}\n' ''
ENVOY_TEST_GO_OVERLAY="$m/overlay.json" scalar_api; echo "exit $?"
rm -rf -- "$m"

# Counted before the hold: an answer that names a person is counted before the hold gate's
# verdict is mapped onto it. The earlier-deadline row holds eight seconds, and the passed-deadline
# row holds more than zero.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$introspect" $'\treturn HoldAnswer(answer, p.exchange.Hold.Decide(ctx, person))\n' \
  $'\tanswer.ValidFor = new(validFor(answer, time.Now()))\n\treturn HoldAnswer(answer, p.exchange.Hold.Decide(ctx, person))\n'
python3 - "$m/introspect.go" <<'PY'
import pathlib, sys
path = pathlib.Path(sys.argv[1])
text = path.read_text()
old = "\tanswer.ValidFor = new(validFor(answer, time.Now()))\n\treturn answer, nil\n}"
if text.count(old) != 1:
    sys.exit("expected one post-check assignment")
path.write_text(text.replace(old, "\tif answer.ValidFor == nil {\n\t\tanswer.ValidFor = new(validFor(answer, time.Now()))\n\t}\n\treturn answer, nil\n}"))
PY
ENVOY_TEST_GO_OVERLAY="$m/overlay.json" scalar_api; echo "exit $?"
rm -rf -- "$m"

# Rounded up: a positive fraction of a second counts as a whole one. The 3.999-second rows hold 4
# and the half-second rows hold 1.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$introspect" $'\treturn int64(left / time.Second)\n' $'\treturn int64((left + time.Second - 1) / time.Second)\n'
boundary -overlay="$m/overlay.json"; echo "exit $?"
rm -rf -- "$m"

# A missing old member: the producer writes jkt under another name. The released verifier refuses
# the live row with its own key_mismatch, through the unchanged probe. It needs $released from
# the commands above.
m=$(mktemp -d "$TMPDIR/scalar-control.XXXXXX")
mutate "$m" "$wire" '`json:"jkt,omitempty"`' '`json:"missing_jkt,omitempty"`'
ENVOY_TEST_GO_OVERLAY="$m/overlay.json" released_live; echo "exit $?"
rm -rf -- "$m"

scalar_api; echo "exit $?"
boundary; echo "exit $?"
released_live; echo "exit $?"
```

After every run, remove the release's two exact directories created above:

```sh
rm -rf -- "$released" "$captures"
```

## Measuring the related-item check on a project's duplicates

`related-recall.sh` copies one project's pairs of issues closed one into the other, and every other
issue of the project they compete with, from a Dispatch server into a JSONL file, for
`TestRelatedRecallOnDuplicates` (`internal/dispatch/api`). A pair is a done issue whose close
reason names one other issue that covers it: `Duplicate of`, `Duplicate:`, `Folded into`,
`Covered by` or `Superseded by`, in any case, followed by a Dispatch issue reference
(a Dispatch link to `<KEY>`, a bare `<KEY>` of one of the server's projects, or an `/issues/<KEY>` link).
The close reason is the issue's last top-level message posted at or before its close, the message
`dispatch issue-update --status done --reason` posts just before the close; the `issue.closed`
event carries no reason. A reason naming only a pull request, several issues or the issue itself
is not a pair. A reason its author deleted since has no words left and is counted as deleted,
never as no reason. Two closes naming the same two issues make one pair, by the first close.

Each pair's query is its later-filed issue as filed: its first title and first spec version. That
is the closed issue when the issue its reason names came first (forward), and the named issue
when that came later (reversed). The target, the issue the check should list, is the earlier one,
its title and spec as of the query's filing. Pairs naming another project's issue, or one that
does not exist, are counted and left out. It reads with the caller's own token, sends only
`GET`s, one at a time, and prints counts only: done issues read, close reasons with a wording,
close reasons deleted since, those that are not a pair by what they name (`no_reference` is a
wording followed by no issue or pull request), pairs found and kept per wording with forward and
reversed, pairs left out by reason, chains (a pair's named issue itself closed into another), and
issues copied.

```bash
DISPATCH_URL=<server> DISPATCH_TOKEN_FILE=<token file> \
  packages/envoy/scripts/related-recall.sh <project> "$TMPDIR/recall.jsonl"
```

The file is production data: it is written with mode 600 and never committed. The test loads it
into a fresh test database, every issue open, under its own key, with its latest title and spec.
For each pair it sets the target's title and spec to their text at the query's filing, takes the
query out of the search, refreshes the term statistics, runs the check's old 40-word OR query and
its keyword search over the query's text, then puts both issues back. It prints each pair's
wording, direction, the target's rank in each search and whether each lists it among its three
related items, then the counts per wording and over every pair. An idf-weighted coordination rank
of the same terms is printed beside them as an experiment. `DISPATCH_RECALL_REQUIRE_NO_LOSS=1`
fails it if the keyword search lists fewer targets than the old query.
`TestRelatedCheckLatencyOnRecallCorpus` loads the same corpus and prints the keyword search's p50,
p95 and max over 20 runs for the text of the issue `DISPATCH_RECALL_LATENCY_ISSUE` names and for a
10,000-word spec, and the refresh's duration.

```bash
cd packages/envoy && DISPATCH_TEST_DATABASE_URL=<test database> DISPATCH_RECALL_CORPUS="$TMPDIR/recall.jsonl" \
  go test ./internal/dispatch/api -run 'TestRelatedRecallOnDuplicates|TestRelatedCheckLatencyOnRecallCorpus' -v -count=1 -timeout 60m
```

Both exports, this one and `near-copy-replay.sh`, read each spec version through
`lib/dispatch-export.sh`. Its `get` refuses a 2xx that is an attachment (`Content-Disposition:
attachment`, in any letter case and with any parameters), a stored file's bytes: the export then
stops, naming the read, and writes no file. So does a version answer with no `markdown` string; a
version whose markdown is `""` is exported as `""`. `dispatch-export.test.sh` holds both rules to a
fake Dispatch, with the real curl, in about a second, and `envoy-go-checks` runs it in the merge
queue: `cd packages/envoy && bash scripts/dispatch-export.test.sh`.

## Measuring Dispatch's statements and its write routes on the seeded database

These are INFRA-325's own measurements: every changed statement's plan and time (A8), and the
median wall time of the six write routes the new triggers slow (A9). Both run against the seeded
measurement database `cmd/dispatch-seed` fills, never against a test database and never against
production. `DISPATCH_BENCH_DATABASE_URL` is the one gate: CI leaves it unset, so CI runs no
measurement.

### The statement timings

`internal/dispatch/benchtime` is the runner, and each package that owns statement texts carries
its own `statement_timing_test.go`, all named `TestStatementTimings`: `internal/dispatch/api`,
`internal/dispatch/refs`, `internal/dispatch/docs`, `internal/dispatch/sessionanswers` and
`internal/dispatch/legion/metrics`, whose one run takes a database `main`'s seeder filled and migrates it itself (its doc comment says how).
`Pair` takes a named pair of statement texts with their arguments, runs `EXPLAIN (ANALYZE, BUFFERS)` of each alternately on one connection, reports planning plus execution as the median of runs 2 to 12, prints both plans and fails when the after text's median is not below the before text's.
`Report` is that same two-sided reading with no bound, for a statement whose gain is real but smaller than the run-to-run spread of the parts it shares a statement with: the gate then sits on the piece whose text differs, as a pair of its own.
`PairBuffers` reads the shared buffers of each side's top plan node, under the plan made for its values and under the generic plan, prints each count with its plan, and fails when the after text does not read fewer under each plan.
The runner records the server settings it found and the subjects it bound (the largest project, its most heavily linked issue, the most anchored document, five sessions, an embedding, three words, and the start of the agents' answers window with its three sessions), each read from the database at run time, so a re-seed moves them with it.
A database seeded before the seed wrote deliveries holds no answers subjects, so every package's `TestStatementTimings` then fails when it binds its subjects: seed the database again with this checkout's `cmd/dispatch-seed`.

```bash
cd packages/envoy && DISPATCH_BENCH_DATABASE_URL=<seeded database> \
  go test -run TestStatementTimings -v -count=1 -timeout 90m \
  ./internal/dispatch/api ./internal/dispatch/refs ./internal/dispatch/docs ./internal/dispatch/sessionanswers
```

A statement whose gain needs a table a migration of this release adds has no such pair, because one schema cannot hold both sides of it.
`Before` and `After` measure one side of such a statement alone, with its plan and no bound, each line naming the side it read: the after side on a database at this release's schema, the before side on one migrated from the release before it.
Running this same test against each of the two databases is what puts the two sides together.
A statement whose gain needs only an index is a pair all the same, as `benchtime`'s package comment says: its before side's `Setup` drops that index, or puts back the one the release before read through, in the measuring transaction, which the run rolls back, so one database holds both sides.
Each test file says which statement is under which protocol and why.

`TestRelatedTermsRefreshTiming`, in `internal/dispatch/api`, measures the related-terms refresh,
which has no statement pair: it times one whole pass of the release before this one, one whole
pass of this build with no change, and eleven rounds each preceded by a hundred item writes
outside the timed part, and reports the median of the eleven. It writes 1,100 items to the
database it measures and leaves them there, so run it after the statement timings.
Its verdict is the wall time of those passes, which a loaded machine moves as much as the code
does, so it also needs `DISPATCH_BENCH_TIMING` set, and it skips without it.

```bash
cd packages/envoy && DISPATCH_BENCH_DATABASE_URL=<seeded database> DISPATCH_BENCH_TIMING=1 \
  go test -run TestRelatedTermsRefreshTiming -v -count=1 -timeout 90m ./internal/dispatch/api
```

### The write routes

`route-timings.sh` times the six write routes against one running server: the median wall time of
50 requests to each of `POST /api/v1/issues/{key}/comments`, `.../asks`, `.../messages`,
`.../artifacts` under a name that already exists, that same upload over a 100-660 KB document,
and `PATCH /api/v1/issues/{key}` with a title alone. It prints one tab-separated line per route -
the label, the route, the median in milliseconds and every reading - so a reader sees the spread.

The caller gives it the base URL and the issue key, so one command measures the base server and
the head server, and the plan's three base-and-head pairs are a loop:

```bash
for round in 1 2 3; do
  packages/envoy/scripts/route-timings.sh --url "$BASE_URL" --issue SEED1-1 --label "base-$round" >>runs.tsv
  packages/envoy/scripts/route-timings.sh --url "$HEAD_URL" --issue SEED1-1 --label "head-$round" >>runs.tsv
done
packages/envoy/scripts/route-timings.sh --summarise runs.tsv
```

`--summarise` prints each route's runs, the highest base run - what a rise is judged against,
since a rise inside the spread of the base runs is no rise - and each head run against it.
`DISPATCH_USER` names the caller (default `bench`), and the server must take it as a human
identity. The script writes 50 comments, 50 asks, 50 messages, 100 document versions and 50 title
edits for every run, which is what A9 measures: run it after the statement timings, and re-seed
before anything reads a row count again. `--requests`, `--body-bytes`, `--artifact` and
`--large-artifact` are the knobs; `--help` lists them.

### The split of search's buffer reads

`TestSearchReadSplitScript` and `TestSearchReadSplitReport` (`internal/dispatch/api/search_split_test.go`)
split the shared buffer reads of search's keyword statement and meaning statement.
For the rare, the medium and the common word, in the every-project form and the one-project form,
they compare `main`'s statements at 497581c7 (`search_oracle_test.go`) with the head's. Each run is
split into the keyword arms' ranking, the keyword arms' reads of their matches, each meaning arm,
the page and `CTE q`. The ranking is the keyword arms' reads less those of the same statement with
a constant rank in place of `ts_rank_cd`. Unlike the measurements above, this one also runs against
production: psql runs every statement, so the production run needs only the read login's command
(below). The tests skip unless their variable is set, so CI runs neither.

The pipeline has five steps. `$OUT` is an empty directory under `$TMPDIR`, and `$URL` is the
database measured.

```bash
cd packages/envoy
# 1. Write subjects.sql: benchtime's rules for the project, its issue's vector and the three words.
DISPATCH_SEARCH_SPLIT_OUT=$OUT go test -count=1 -run '^TestSearchReadSplitScript$' ./internal/dispatch/api
# 2. Read the subjects of the database measured.
psql "$URL" -X -q -At -v ON_ERROR_STOP=1 -f "$OUT/subjects.sql" -o "$OUT/subjects.json"
# 3. Write split.sql and split.json. The test prepares each statement on a migrated database of its own
#    to learn its parameter types; on the seeded database it also holds subjects.json to benchtime's rules.
DISPATCH_SEARCH_SPLIT_OUT=$OUT DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_BENCH_DATABASE_URL="$URL" \
  go test -count=1 -run '^TestSearchReadSplitScript$' -v ./internal/dispatch/api
# 4. Explain every run; psql writes each plan under $OUT/plans.
psql "$URL" -X -q -v ON_ERROR_STOP=1 -f "$OUT/split.sql"
# 5. Print each part's medians, spreads and match counts, and apply the rule.
DISPATCH_SEARCH_SPLIT_IN=$OUT go test -count=1 -run '^TestSearchReadSplitReport$' -v ./internal/dispatch/api
```

Each run is `explain (analyze, buffers, verbose, format json) execute` of a statement prepared once,
in a read-only transaction that is rolled back, under `plan_cache_mode = force_custom_plan` and the
meaning scan's settings without the server's 15 s bound. The meaning statement is the one the
server picks for the form, from whether the embeddings `project_key` fill is done (`filled` in
`subjects.json`). Each side takes 5 runs of each statement unless `DISPATCH_SEARCH_SPLIT_RUNS`
says otherwise, alternating `main`'s side and the head's, and each run is followed by its run with
the constant rank. The 240 plans of 5 runs at `--scale 0.01` took one minute in the pod.

A word that this public repository may not name (a person, a customer, a company, a repository
or a host) is passed over for the next word by the same rule: give step 2
`-v pass_over='{word,...}'`. split.sql writes each plan to the absolute path of `$OUT` where step 3
ran, so run psql where that path is writable.

The report prints each run's parts with their shared hit and read blocks, and their sum beside
the run's total. Then it prints each part's median and spread (the largest run less the smallest)
on each side. The meaning document arm passes when the head's median is below `main`'s; every
other part but `CTE q` passes when the head's median is within `main`'s spread of `main`'s
median. It also prints the matches of each of the head's keyword arms, and fails when the common
word matches 1,000 or fewer items of every kind. Last, apart from the split and judged by no rule,
it prints the joined statement's plans: each plan file with its top node and total cost, and for a
custom plan its execution time and shared buffers, and then for each side and word one line that
names the custom plan with its median time and buffers, the same plan explained without
`ANALYZE`, and the side's generic plan with its top node and total cost. A run cut twice reads as
cut, with its refusal; a plan file that is not there reads as not run, which is every plan beside
the split after `split.sql`. The plans the parser was written from are in
`internal/dispatch/api/testdata/search_split`, and its `README.md` says how they were captured.

#### The production form

On production the reads go through a production read-only login. The rules in the deployment
repository's read-only database guide (`reads.md`) allow
one run of its one command for each read: `psql -X -q -w -v ON_ERROR_STOP=1 --single-transaction
-c 'SET TRANSACTION READ ONLY' -f - <conninfo>`, with the query on its input and a token of the
login as the password. psql opens the read-only transaction itself, so a read sends no `BEGIN`,
`ROLLBACK`, `SET TRANSACTION`, `PREPARE`, `EXECUTE`, session `SET` or psql backslash command, and a
read written by hand writes `public.` before each name of the database. `subjects.sql` and
`split.sql` break those rules, so steps 1 and 3 also write a production form beside them, in the
same `$OUT`:

- `subjects-read.sql`, written at step 1: the read of `subjects.sql`, which also writes each name
  with its schema (`public.issues`), with the words to pass over written in in place of psql's
  variable. `DISPATCH_SEARCH_SPLIT_PASS_OVER` lists them, comma-separated, for step 1; unset or
  empty, it passes over none. It prints the same JSON as `subjects.sql`.
- `split-read/NNN-<name>.sql`, written at step 3: one file for each explain, numbered in the order
  `split.sql` runs them. A file holds `set local search_path = public`, the run's settings and one
  `explain (analyze, buffers, verbose, format json)` of the server's statement text byte for byte,
  with each parameter written in as its value cast to its type, such as `(20::bigint)`. Postgres
  plans that text as it plans the prepared statement for the same values under
  `plan_cache_mode = force_custom_plan`. Under that `search_path` it looks up each bare name of the
  text in `pg_catalog` and then in `public` alone, matching explicit `public.` qualification while
  keeping the server's exact SQL text intact. Each plan goes to
  the file `split.sql` writes for the same run, so step 5 reads either form alike.
- After the split's runs, the plans of the joined meaning statement in the one-project form, on
  both sides, which the report prints apart from the split and judges by no rule. A search runs
  that statement for a request that names a filter, and for a project while the fill is not done,
  and its plan can change to the generic plan after a connection's fifth run of it. Where the fill
  is done, so that the one-project form runs the scoped statement, these are runs of the joined
  statement, as many a side as the split's, alternating the sides; where it is not done, the
  split's own runs of it serve. Then, for each word and side, the same custom plan explained
  without `ANALYZE`, which runs nothing, and for each side `explain (generic_plan, verbose, format
  json)` of the text with its parameters. Their plan files are under `joined/`, and `split.sql`
  runs none of them.
- `split-read/list.tsv`: one line for each file, in their order, tab-separated: the file, the plan
  file it writes, and its part. The part is `split` for a run of the split, which the rule judges,
  and `joined-custom`, `joined-plain` or `joined-generic` for the joined statement's plans beside
  it. The paths are relative to `$OUT`.

psql prints a plan as clean JSON only with `-A` (unaligned) and `-t` (tuples only). Without `-A`
it pads the text and ends each line with `+`; without `-t` it adds a header and a row count. Both
are output options and send nothing, so the production run adds them to the command, and writes
each answer to its file with shell redirection. The files hold UTF-8, the headline options' two
private-use characters among them, which psql sends as they are: the pod's client encoding is
UTF8.

Each file runs in a session of its own, where `split.sql` runs every plan in one session, so a plan
of the production form also counts the catalog pages a new session reads as it runs the
statement. On the seeded database at `--scale 0.01`, the 240 plans of the production form had the
nodes, indexes and estimated costs of `split.sql`'s 240 plans of the same runs, and read 0 to 211
shared buffers a plan more; `main`'s run and the head's read the same more in 117 of the 120 pairs.
The 248 files took 3 minutes in the pod.

The production run, outside the agents' peak hours. `read_file` is the read login's command with
the `PGPASSWORD` line of `reads.md`, its query read from the file `$1` and its answer written to
`$2`. Step 3 takes 3 runs a side, and has no `DISPATCH_BENCH_DATABASE_URL`:

```bash
cd packages/envoy
read_file() {
  PGPASSWORD="$(<the token command of reads.md>)" \
    psql -X -q -w -v ON_ERROR_STOP=1 -A -t --single-transaction -c 'SET TRANSACTION READ ONLY' -f - "<the conninfo of reads.md>" \
    < "$1" > "$2" 2> "$2.err"
}
# 1. Write subjects.sql and subjects-read.sql.
DISPATCH_SEARCH_SPLIT_PASS_OVER='<word>,...' DISPATCH_SEARCH_SPLIT_OUT=$OUT \
  go test -count=1 -run '^TestSearchReadSplitScript$' ./internal/dispatch/api
# 2. Read the subjects: one run of the command.
(cd "$OUT" && read_file subjects-read.sql subjects.json) || cat "$OUT/subjects.json.err"
# 3. Write split.sql, split.json and split-read/.
DISPATCH_SEARCH_SPLIT_OUT=$OUT DISPATCH_SEARCH_SPLIT_RUNS=3 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  go test -count=1 -run '^TestSearchReadSplitScript$' -v ./internal/dispatch/api
# 4. One run of the command for each file, in turn, in list.tsv's order.
(cd "$OUT" && while IFS=$'\t' read -r file output part <&3; do
  if [ -s "$output" ] || [ -e "$output.refused" ]; then continue; fi    # written, or recorded as cut, by an earlier pass of this loop
  cut=0
  until read_file "$file" "$output"; do
    if grep -q 'too many connections for role' "$output.err"; then sleep 30; continue; fi
    if ! grep -q 'canceling statement due to statement timeout' "$output.err"; then
      echo "stopped at $file ($part):" >&2; cat "$output.err" >&2; exit 1
    fi
    if [ $((cut += 1)) -eq 1 ]; then echo "$output" >> warm-second.txt; continue; fi    # cut once: run again at once, warm
    if [ "$part" != joined-custom ]; then
      echo "stopped at $file ($part), cut twice:" >&2; cat "$output.err" >&2; exit 1
    fi
    mv "$output.err" "$output.refused"; break    # a joined run cut twice is recorded as cut, and the run goes on
  done
  rm -f "$output.err"
done 3< split-read/list.tsv)
# 5. Print each part's medians, spreads and match counts, apply the rule, and print the joined plans.
DISPATCH_SEARCH_SPLIT_IN=$OUT go test -count=1 -run '^TestSearchReadSplitReport$' -v ./internal/dispatch/api
```

Step 4 keeps the read login's rules. Runs take turns: it runs one file at a time, one `psql` for
each, which exits when its explain ends, and never two at once, since the login's connection limit
of 2 is for every pod together. On `too many connections for role` it waits 30 s and runs the file
again. The 30 s rule: the login holds every statement to its `statement_timeout` of 30 s, which no
file sets, since the login refuses a `SET` of it. A file that stops with `canceling statement due
to statement timeout` runs again at once, so the second run reads warm caches, and
`warm-second.txt` lists its plan file. A run of the split that stops again stops step 4: it has no
result, and the run reports it with its plan file (`split.json` names its word, form, statement and
side) and the refusal text, rather than measure it another way, since an `explain` without
`analyze` reads no buffers. A joined custom run that stops again is recorded as cut: its refusal
goes to `<plan file>.refused`, and step 4 goes on. Any other refusal stops step 4 with the file and
psql's error, and `reads.md` says what each refusal means. Step 4 passes over a plan file already
written or recorded as cut, so the same loop, run again, goes on from the file that stopped it.

## coverage-scale.sh

Times the coverage counts' fill and recount (`CountsDeps.fill` and `CountsDeps.recount`, the statements of the counts that read every row they count) at production's size and a larger scale,
the recount in six states of `embeddings`, four of its visibility map and statistics and two after an embedder change,
and judges them against the bounds the counts loop holds them to:
four times the fill at the largest scale must stay within `coverageFillTimeout`, and four times the longest whole recount there within `coverageRecountTimeout`.
The route reads the kept counts and never `main`'s coverage statement, so the test no longer times that statement as the route's.
It runs `TestCoverageStatementScale` (`internal/dispatch/embedqueue`), which builds a synthetic corpus in a database of its own at each scale:
`testdata/coverage_corpus.sql`, production's counts and proportions of 2026-11-17 times the scale
(11,151 issues, 216,414 document versions and 984,012 window rows at scale 1),
with texts cut from this repository's `docs/` and `skills/` and each issue's spec of a size sampled from real specs.
The load runs with its tables' triggers off, so no count holds anything of the corpus, as at the first deploy of the counts.
Autovacuum is off on `embeddings`, so nothing but the test sets its visibility map or its statistics.
Once the corpus is loaded and the record step has run, it drops the two window indexes, `embeddings_window_embedded_since` and `embeddings_window_unembedded_since`, and builds each again with its migration's own statement, read from its file under `internal/dispatch/store/migrations` and run outside a transaction as the migration runner runs it,
timing each build and reading each index's size:
the downtime a deploy of those migrations takes, since Dispatch migrates before it serves.
It then times the fill once, before any count, so its refresh computes every issue's state row.
On each corpus it then times the whole recount in six states in turn:
`fresh`, every table vacuumed and analyzed;
`third`, one row of every third heap page of `embeddings` updated and the table analyzed, so about a third of its pages are not all-visible;
`all`, one row of every page updated and the table analyzed, so no page is all-visible;
`stale`, the table vacuumed, one row of every even page updated and the table analyzed, then one row of every odd page updated with no analyze after it,
so no page is all-visible while the statistics still record about half of them all-visible;
`embedder`, the configured embedder changed to another identity, whose identity step (`dropForeignVectors`, over every covered kind) drops every vector the corpus holds, with no analyze after it, so the statistics are the `stale` state's;
and `embedder-analyzed`, the same table analyzed.
The test fails the `stale` state unless its statistics record at least 0.3 of the pages all-visible (`laggingVisibleShare`), the share from which an earlier version of `main`'s coverage statement read the windows by index-only scans, which fetched every window row from the heap one at a time in such a state,
and the `embedder` state unless the identity step dropped a vector; it logs how many it dropped.
The fill and each recount run under a bound of 3 hours rather than their own, so each is timed to its end, on a pool whose statements a tracer times, so each group statement's time is read too:
the refresh of the issues' state rows, then the issue's group, the window kinds' group and each not-indexed kind's.
After each recount it checks that the kept counts and `main`'s two statements answer the same rows in one snapshot, for the state's configured identity (the new one from `embedder` on).
It drops the database before the next scale.

It runs as a Job in the cluster's `builds` namespace, never in an issue pod.
It starts a Postgres of its own on 127.0.0.1:5433 with `legion-testpg ensure`, where an issue pod's own test server already listens,
and a corpus of production's size is more disk than an issue pod may use;
the script refuses to start where a server already answers on that port.
It needs the worker image, which carries Go, the PostgreSQL 18 server with pgvector and `legion-testpg`,
and a scratch disk of about 10 GB for scales 1 and 2:
one scale's database at a time, the write-ahead log, the Go caches and the clone;
under `COVERAGE_SCALE_SERVE=1`, room for a second database at the largest scale, the copy below.
The Job runs it from `packages/envoy` of a clone:

```bash
cd packages/envoy && COVERAGE_SCALE_SCRATCH=/scratch scripts/coverage-scale.sh
```

`COVERAGE_SCALE_SCRATCH` (default `/scratch`) names the scratch disk.
The server's data directory (`LEGION_TESTPG_DIR`), `GOCACHE`, `GOTMPDIR`, `GOMODCACHE` and the tests' logs, `coverage-scale.log` and `coverage-fill.log`, go under it.
`DISPATCH_COVERAGE_SCALES` (default `1 2`) lists the scales, space-separated, and reaches the test as it is.
The fit needs two scales, so a run names at least two.
The script sets `LEGION_TEST_PG_DSN` and `DISPATCH_COVERAGE_SCALE_URL` itself,
both to `postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable`.

It prints the server's version and the settings the times depend on
(`shared_buffers`, `work_mem`, `maintenance_work_mem`, `jit`, `max_parallel_workers_per_gather`, `effective_cache_size`),
then the test's output: for each scale the corpus's counts, each window index's build time and size, the fill's time, the report kind by kind and the items;
and for each state how many vectors its embedder change dropped, how many pages of `embeddings` the statistics record as all-visible and that share, the database's size,
and the whole recount's time with each of its statements'.
Each scale ends with a line that starts `coverage-scale: scale`, which names its items, the fill's time and each state's whole recount, each with its statements' times.
Read the result from the last line that starts `coverage-scale:`, which the script prints again, after every scale's line, as its last line.
It names the scales and S, the largest of them, with its items;
the fill at S and four times it against `coverageFillTimeout`;
the longest whole recount at S, its state, and four times it against `coverageRecountTimeout`;
each window index's build time and size at every scale;
then, for each state, the vectors dropped where the state changes the embedder, the share of pages the statistics record as all-visible and the whole recount, at the two smallest scales,
and the item count at which the whole recount would reach `coverageRecountTimeout` by a linear fit and by a power law `t = a × s^k` through the two points,
with the smaller of the two as a multiple of the 1 × corpus's items.
It ends with the slowest state, the one with the smallest multiple, with the corpus size in items at which its whole recount would reach `coverageRecountTimeout` and that size's multiple,
or the states where the recount did not grow between the two scales and no fit is defined.
`pass` means four times the fill at S is within `coverageFillTimeout` and four times the longest whole recount at S within `coverageRecountTimeout`;
`FAIL` means one of them is not.
The script exits with the test's own status, and with 1 when the test printed no `coverage-scale:` line.
CI never runs it: the test skips while `DISPATCH_COVERAGE_SCALE_URL` is unset.

### A server's start at the largest scale (`COVERAGE_SCALE_SERVE=1`)

`COVERAGE_SCALE_SERVE=1`, which reaches the test as it is, adds the fill-length check's start of the head's server on the corpus at S, the largest scale (`TestTheServerFillsTheCoverageCountsAtScale`):

```bash
cd packages/envoy && COVERAGE_SCALE_SCRATCH=/scratch COVERAGE_SCALE_SERVE=1 DISPATCH_COVERAGE_SCALES="1 $S" scripts/coverage-scale.sh
```

At S, once the corpus is loaded, analyzed, its issues' sources recorded and the corpus checked, and before the window indexes are built again or anything is counted,
the test closes every connection to that scale's database and copies it (`create database <name>_serve template <name> strategy file_copy`).
The load ran with its tables' triggers off, so the copy holds the corpus with every vector and no row of `search_coverage_filled`, `search_coverage_counts`, `search_coverage_deltas` or `search_coverage_issues`:
`done_at` is unset, as the first deploy of the counts finds production.
On a connection of its own, closed before the test goes on, it makes the copy what a production database is beside that:
autovacuum on `embeddings` as the migrations leave it, every session committing synchronously,
the boot's `document_search` pass (`store.FillDocumentSearch`) recorded as done, as on every database a server has booted on since that table's release
(the load writes the document versions with their triggers off, so none holds the search vector the pass copies, and the pass would end the boot),
and the corpus's tables vacuumed and analyzed, so the server's fill reads pages whose hint bits and visibility map are set, as the scale test's own fill does.
It prints the copy's name on a line that starts `coverage-scale-database:` and leaves the copy.

The script then runs `TestTheServerFillsTheCoverageCountsAtScale` (`cmd/dispatch/coverage_fill_scale_test.go`) with `DISPATCH_COVERAGE_FILL_URL` naming the copy, whatever the scale test's verdict,
and drops the copy after it.
The test starts the head's binary on the copy, reads from the server's own lines `since_start_ms` of `dispatch: listening`,
the timeout the fill's start line names (`coverageFillTimeout` in force), the fill's `elapsed_ms`, and the fill's end against the listening line's time,
and stops the server once the fill line is logged.
It starts it again, now with `done_at` set, and reads whether it logged a fill, `since_start_ms`, the timeout the recount's start line names (`coverageRecountTimeout` in force), the recount's `elapsed_ms`, and the recount's end against the listening line's time.
It prints one line that starts `fill-length:` for each of these, and last a line that starts `fill-length: pass` or `fill-length: FAIL` naming every one.
A missing line fails it at once.
The first start fails it when the server listened after its fill ended, when the fill failed or reached its timeout, or when `coverageFillTimeout` is less than four times the fill's time;
the second when it logged a fill, when the server listened after its recount ended, when the recount failed or reached its bound, or when `coverageRecountTimeout` is less than four times the recount's time.
The test hands `DISPATCH_TEST_COVERAGE_FILL_TIMEOUT`, when its own environment sets it, to both starts: the negative control's way to run the server with a fill timeout below four times the fill.

The script prints the `coverage-scale:` lines again and then the `fill-length:` lines, each test's verdict last.
It exits with the scale test's status when that is not 0, and otherwise with the server test's;
and with 1 also when the test printed no `coverage-scale-database:` line, when the server test printed no `fill-length:` line, or when the copy was not dropped.

## session-titles-scale.sh

Times what the first boot of the release that carries `session_titles` does before it listens, on a store larger than production's (R4 of that release's scale contract).
That release is the one whose last migration is `20261117100016`, and the four migrations the timed span applies are `20261117100008`, `20261117100010`, `20261117100015` and `20261117100016`.
The timed span applies those four with `store.MigrateThrough` at `20261117100016`, which runs the same internal runner as the boot's `store.Migrate`, stopped at that version, and then runs the unchanged `store.FillSessionTitles`.
It runs `TestSessionTitlesBootScale` (`internal/dispatch/store`), one run for each session count, each on a database of its own, which it creates and drops.
A run migrates its database with every shipped migration up to `20261117100016` but those four, and with none of a later release, which may depend on them.
It writes 15,000 issues across 22 projects (161 open and 540 done P0 issues among them, production's counts of 2026-11-23),
and writes the floor of events: the larger of 1,500,000 and 1.25 times production's newest event id, every one a `comment.created` event by a session actor that stamps a title, spread evenly over the run's sessions.
Each event's payload is about 1.7 KB of JSON that does not compress, so each heap row stays as wide as a row Postgres keeps whole, under its 2 KB TOAST threshold; production's mean payload is about 2 KB.
It then vacuums and analyzes `events` and `issues`, checkpoints, and times `MigrateThrough` and the fill.
A run fails when its store holds fewer events than the floor, when the span's runner applied anything but the four (its failure still reads `Migrate applied <n> of the slice's 4 migrations`), when the fill left a session without its title, or when the span took more than 60 s,
the bound that, with the boot's 30 s database probe and its other steps before `/healthz`, keeps the boot inside the compose deployer's 90 s (`wait_for_health` in `deploy/scripts/autodeploy.sh`).

It runs as a Job in the cluster's `builds` namespace, beside a Postgres of the Job's own, never against a server that holds anything of value.
The Job runs it from `packages/envoy` of a clone of the commit under test:

```bash
cd packages/envoy && DISPATCH_SESSION_TITLES_SCALE_URL=postgres://postgres:<password>@127.0.0.1:5432/postgres?sslmode=disable \
  DISPATCH_SESSION_TITLES_SCALE_NEWEST_EVENT_ID=<production's newest event id> scripts/session-titles-scale.sh
```

`DISPATCH_SESSION_TITLES_SCALE_NEWEST_EVENT_ID` is production's newest event id on the day of the run, read through `GET /api/v1/events/log?after=<id>&limit=1` (the highest `after` that still answers an event).
`DISPATCH_SESSION_TITLES_SCALE_SESSIONS` (default `110000 11000`) lists the session counts, space-separated.
`DISPATCH_SESSION_TITLES_SCALE_LOAD` is the negative control's alone: each run loads that many events instead of the floor, and must fail its count check.
`SESSION_TITLES_SCALE_SCRATCH` (default `/scratch`) holds `GOCACHE`, `GOTMPDIR` and the test's log, `session-titles-scale.log`.
A run needs room on the server's disk for its database and write-ahead log at the event floor it loads, and that grows with the floor; size the disk from a measurement at that input, not from a fixed figure.

It prints the server's version and the settings the times depend on, then the test's output, then each run's line that starts `session-titles-scale:` again, last.
That line names the verdict, the node (`NODE_NAME`), the CPUs, the server's version, production's newest event id, the floor, the event count, the heap's and the TOAST table's sizes, the mean payload, the sessions and the issues,
and the time of the migrations, the time of the fill, the span and its margin under 60 s.
The script exits with the test's own status, and with 1 when the test printed fewer such lines than the runs it was given.
CI never runs it: the test skips while `DISPATCH_SESSION_TITLES_SCALE_URL` is unset.

## going-smoke.sh

Proves, on a booted server, that the real `envoy-dispatch` binary answers a question over HTTP and
streams it. It builds `./cmd/dispatch`, starts the fake chat-completions model it serves itself,
boots the binary against `DATABASE_URL` with `DISPATCH_ANSWERER=endpoint` pointed at that model,
reads `GET /api/v1/going/capability` and refuses anything but `{"model_configured":true}`, seeds a
project and an issue whose own text is worth citing through the API as the identity header's
person, asks a question of that issue over `POST /api/v1/going/requests` and prints the run's id
and `ends_at`, then prints every frame of `GET /api/v1/going/requests/{id}/stream` as
`<elapsed ms> <event> <data>` as it arrives, so two builds' runs diff, with the first `text`
frame's arrival on a line of its own. It ends `going-smoke: OK` only when the stream carried at
least one `text` frame, exactly one `item` frame naming the seeded issue and exactly one terminal
frame, and the first `text` frame arrived before the stream ended; any refusal names what was
missing and prints the server's and the model's logs. It needs `curl`, `jq`, `python3`, `openssl`
and `psql`, and names the one it cannot find.

No cloud model is called: the model is a fake the script starts. It serves TLS, because
`DISPATCH_CHAT_ENDPOINT` is an absolute https URL with a host and no query or fragment
(`cmd/dispatch/answerer.go`, `chatEndpoint`), so the run makes a self-signed certificate for
`127.0.0.1` with the IP in a subject alternative name, serves it from a small `python3` server and
hands the binary `SSL_CERT_FILE`, which Go's `crypto/x509` reads — no setting of Dispatch's own is
bent to admit a plain-http endpoint. The fake answers a streamed completion that links the seeded
issue by the href the server gave it, in several frames with a pause between them, and refuses any
call that does not present the bearer `DISPATCH_CHAT_TOKEN_FILE` holds, so a run that reports OK is
one whose token file reached the call. The server runs with a throwaway `HOME`, a made-up agent
token and a trusted identity header, so it reads no operator configuration and holds no credential,
and with NATS off. `DATABASE_URL` names the Postgres server rather than one database: the run makes
a database of its own on it, which the binary migrates as every start does, and drops it at the end.

```bash
legion-testpg ensure
cd packages/envoy && DATABASE_URL="$LEGION_TEST_PG_DSN" bash scripts/going-smoke.sh
```

Options:

- `--binary <envoy-dispatch>` — run this binary instead of building `./cmd/dispatch` from this
  checkout.
- `--model-status <code>` — answer every call to the fake model with that status instead of a
  completion. `--model-status 401` is one negative control: the stream carries
  `error ANSWER_FAILED` and nothing else, and the run exits 1 naming the frames it did not get.
- `--no-model` — boot the server with `DISPATCH_ANSWERER` unset and no `DISPATCH_CHAT_*` setting.
  That is the other negative control: the capability route answers `{"model_configured":false}`
  and the run exits 1 naming it.

No CI job runs this one, and none should: it builds the binary, boots a server, serves TLS and
reads an answer as it streams, which takes a machine with a Postgres server and the better part of
a minute, and what it proves is that a reader gets an answer on a real deployment's own path — a
thing a person reads rather than a status a job reports. Run it by hand, or as the role proving a
change to `going/`, to the answerer settings in `cmd/dispatch`, or to the three `going` routes, and
paste its output: the frame lines are the evidence.
