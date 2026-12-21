# Envoy diagnostic scripts

## database-roles-check.sh

Builds and runs the database-role process proofs, with a `bootstrap` mode that needs no released-image input.
The proofs' files in `cmd/cipherd` (`roles_*_multiprocess_test.go`) carry the `databaseroles` build tag in place of `multiprocess`, so no Bazel target builds them; this script builds its driver with both tags, beside the package's multiprocess helpers.
Control patches require exact context and create no backup files: `all:migrations` would embed those backups and the loader would refuse them before the intended fault runs.

## prepare-cipher-roles-fixture.sh

Prepares an existing compatible Cipher schema on an isolated disposable PostgreSQL 18 server.
Never use a production URL, a production proxy, or `OMP_SESSION_SQL_DSN_FILE`.
The administrator must be separate from all three existing LOGIN fixture roles.

```bash
envoy-broker database-rights > "$TMPDIR/cipher-rights.json"
sha256sum "$TMPDIR/cipher-rights.json"
bash packages/envoy/scripts/prepare-cipher-roles-fixture.sh \
  --admin-dsn-env CIPHER_ROLES_FIXTURE_ADMIN_DSN \
  --inventory "$TMPDIR/cipher-rights.json" \
  --old-login fixture_old \
  --migrate-login fixture_migrate \
  --serving-login fixture_serving
```

`CIPHER_ROLES_FIXTURE_ADMIN_DSN` holds the administrator URL.
The script takes its environment-variable name, never the URL as an argument.
Use a libpq-compatible URL because the script connects through `psql`.
Do not add `search_path` as a URL query parameter; the preparation SQL selects `public` itself.
It accepts only loopback or Unix-socket servers and database names beginning `cipher_roles_fixture_`.
The three login names must be distinct PostgreSQL identifiers, each at most 63 UTF-8 bytes.
They cannot name a fixed application or `pg_` system role.
The script creates no database, LOGIN, password, or application schema.
Supply the compatible migrated schema and its LOGIN roles first.
It needs Bash, Python 3 and `psql`.

The script validates the complete canonical inventory before opening a connection.
The inventory must match this checkout's internal policy, embedded migration-set digest and canonical bytes.
Unknown fields, changed grants or object identities, duplicate JSON keys, unknown formats and stale digests fail.
It accepts no arbitrary migration-file argument and maintains no independent grant list.
The reader is `internal/cipher/store/roles_generate.py`; it consumes the same JSON source and SQL template as the Go renderer.

Preparation takes storetest's existing template lock on the server's `postgres` control database.
A separate administrator transaction performs the changes while that lock remains held.
It creates or validates the fixed safe NOLOGIN roles `cipher_migrate` and `cipher_serving`.
It rejects unsafe same-name fixed roles rather than accepting or repairing them.
The administrator retains database and `public` ownership and prepares their exact ACLs.
It transfers only inventoried application objects to `cipher_migrate`.
Indexes, TOAST and automatic types follow catalog ownership dependencies.
An unknown application object or extension member aborts the transaction.

The script removes each fixture login's unsafe attributes, memberships, role settings and delegated parameter rights.
PUBLIC delegated parameter privileges make the fixture server unsafe and cause a refusal.
It removes excess object, column, schema, database and default ACLs.
The old and serving logins inherit `cipher_serving` without ADMIN OPTION.
The migration login can SET ROLE to `cipher_migrate`, but does not inherit it.
The migration LOGIN also receives `database.migration` rights directly from the canonical inventory.
This is CONNECT on the current policy: PostgreSQL checks it before applying the startup role, so the NOINHERIT membership alone cannot authenticate to the prepared database.
No second login grant list is maintained.
Serving gets only the exact inventoried DML, sequence USAGE and callable-function EXECUTE.
Future objects receive restrictive defaults and require explicit grants from their creating migration.
The script does not take ownership of `public` for the migration role or add a SECURITY DEFINER helper.

Success exits 0, validation or usage errors exit 2, and database errors return `psql`'s nonzero status.
The success line describes current-source rights only.
An empty `compatible_images` list and unresolved `compatibility_status` are not compatible-release evidence.
The exact released deployed/rollback image digests, source commits and operation proof remain prerequisites for preparation and activation.
No runtime startup guard or launcher conversion is provided by this fixture.

## audit-check.sh

Builds the audit, maintenance and advisory-registry runtime inputs once.
The shared runner uses the same real-process driver for the head and its causal controls.
Its modes are `build`, `writer`, `judged`, `redaction`, `facts`, `backfill`, `generation-lock`, `partitions`, `architecture`, `maintenance`, `locks`, `schema`, `previous-release`, `startup`, `export`, `export-large` and `reader-resources`.

Run the full build and real-process scenarios in CI (the `cipherd_audit_*` and `cipherd_release_scenarios_test` targets of `packages/envoy/cmd/cipherd/BUILD.bazel`, below), not an issue pod.
Set `BROKER_TEST_DATABASE_URL` to an isolated PostgreSQL 18 test server for every mode but `build` and `architecture`, which need no database.
`DEV_BROKER_POSTGRES_URL`, when set, supplies that test URL instead.
`export`, `export-large` and `reader-resources` also need Docker, which their rigs reach through testcontainers-go, and their contained rigs need `AUDIT_PG_SERVICE_CONTAINER`, the PostgreSQL service container whose address they route to.
All path arguments are absolute.

```bash
BASELINE_SHA=$(git merge-base origin/main HEAD)
export BASELINE_SHA
bash packages/envoy/scripts/audit-check.sh build \
  --source-root "$PWD" --head "$(git rev-parse HEAD)" \
  --integration-base "$BASELINE_SHA" --out "$TMPDIR/audit-build"
bash packages/envoy/scripts/audit-check.sh writer \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/writer"
bash packages/envoy/scripts/audit-check.sh judged \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/judged"
bash packages/envoy/scripts/audit-check.sh redaction \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/redaction" \
  --previous-broker "$TMPDIR/audit-build/previous/broker"
bash packages/envoy/scripts/audit-check.sh facts \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/facts" \
  --previous-broker "$TMPDIR/audit-build/previous/broker"
bash packages/envoy/scripts/audit-check.sh backfill \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/backfill" \
  --previous-broker "$TMPDIR/audit-build/previous/broker"
bash packages/envoy/scripts/audit-check.sh generation-lock \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/generation-lock"
bash packages/envoy/scripts/audit-check.sh partitions \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/partitions"
bash packages/envoy/scripts/audit-check.sh architecture \
  --binaries "$TMPDIR/audit-build/head" --out "$TMPDIR/audit-evidence/architecture"
bash packages/envoy/scripts/audit-check.sh maintenance \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/maintenance" \
  --previous-broker "$TMPDIR/audit-build/previous/broker"
bash packages/envoy/scripts/audit-check.sh export \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/export"
bash packages/envoy/scripts/audit-check.sh export-large \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/export-large"
bash packages/envoy/scripts/audit-check.sh reader-resources \
  --binaries "$TMPDIR/audit-build/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --control-manifest "$TMPDIR/audit-build/controls/manifest.json" --out "$TMPDIR/audit-evidence/reader-resources"
```

`build --broker-only` builds only the ordinary broker and agent-secrets, without a tagged broker, driver or controls.
`--integration-base SHA` explicitly archives and builds the integration base.
`build --checks CHECK[,CHECK...]` builds and declares only the controls whose `# check:` header the list names; without it, the build makes every control.
A list of `c-export-fence`, `c-export-large` and `c-reader-resources` alone also skips what only the other modes read: the source-invariant test, the architecture checker, its helper and inventory, the previous serving broker's extraction and the release captures.
A scenario other than `schema` whose check has no control in the manifest is UNKNOWN.
An unrelated mode does not build a baseline merely because `BASELINE_SHA` is set.
The build extracts both previous-release binaries from `testdata/audit-previous-broker-image`.
Their image digest is independent of the integration-base commit.
Every binary manifest records its source identity, SHA-256, supplied flags and embedded Go build information.
The head manifest keeps `broker` ordinary.
It adds `capacity_broker`, a separate `cipher_test_time_unit` build from the same source, only when the selected checks need it.
The tagged head is built when `--checks` is absent or includes `c-maintenance-prerequisite`, `c-export-fence` or `c-reader-resources`.
Other selective builds, including backfill-only and export-large-only, omit it.
Each applicable code control keeps its ordinary `binary` and its own tagged `capacity_binary`, built from the same patched tree.
Both records include the source/head, flags, hash and patch hash.
The seven applicable must-fail property IDs are:

- `replay-reconciles`
- `no-source-during-output`
- `page-bound-before-connection`
- `work-pool-capacity-auth`
- `test-page-bound-ordinary-refused`
- `test-page-bound-cluster-refused`
- `test-page-bound-store-refused`

Seeds that name these IDs in either fail or pass declarations keep the matching head `capacity_binary`, not a separate build.
The runner refuses missing, inapplicable or mismatched variants instead of substituting clean head.
The four stdout build keys do not change.
Only children receive `AUDIT_CAPACITY_BROKER`, selected from those records, while `AUDIT_BROKER` stays ordinary.
The build also compiles the canonical source-invariant test once.
That test scans each control's actual retained source, not the unmodified checkout.
Local callers without supplied binaries share one fallback build until `cmdtest.Main` ends; `writer` and `backfill` share a second one that also builds their integration base.
Children inherit `AUDIT_BINARIES`, so generic fixtures reuse the supplied broker instead of building an unused head.
Copied probe modules omit only `internal/cipher/proxyrules/lean/.lake`, as the control build does, and keep each symbolic link as a link.

The normal compiled page bound is candidate 1, with the unchanged two-second wait and maximum of three.
This is a measurement candidate, not adoption of a production value.
Timed ordinary and writer-produced large-row cases, their bursts, no-load memory/native-piece/fill-budget groups, boot, prior-broker, migration and token-redial cases use ordinary binaries with the override absent.
Only `exportNetwork`, the reader-resource `connections` family and maintenance's `runtimeGrantLogCapacity` use the tagged binary with `BROKER_AUDIT_TEST_GRANT_LOG_PAGE_BOUND=3`.
An unset variable or `NAME=` is absent.
Every nonempty value must be an integer from 1 through 3.
Ordinary builds, Kubernetes and each nondevelopment store independently refuse the input before database access.
It has no Dispatch or TTL dependency and changes no wait or pool.
Ordinary starts and release captures clear inherited overrides.
Capacity rigs append their explicit override last, never to a whole mode's environment.

`writer` drives the independent catalog in `internal/cipher/store/audit_writer_test.go`.
It covers all 18 kinds and every declared call-site/detail variant through real HTTP, CLI and broker-command flows.
Each captured row records the site its flow names and every catalog variant it claims.
`writer-catalog` fails a head row that claims no variant, by its case, and a variant that no real row of a finished run claims.
It checks decision atomicity with a deferred COMMIT failure.
Both session and airlock COMMIT-failure cases observe no released value and the minted token's actual upstream give-back.
Real proxy calls check the log-only AirlockCall path, including `upstream_status` and conditional-cache fields.
The outside-writer, pool-owned-decision and ignored-release-COMMIT mutants must fail their declared properties.
Two more mutants and a seed hold the comparison itself.
`writer-variant-extra-key.patch` adds a key to every `request.created` detail under its unchanged variants and must fail `writer-compatibility`.
`writer-unlisted-shape.patch` writes a `grant.moved` detail that no variant names and must fail `writer-catalog`.
The `writer-missing-held-case` seed compares the head with a private copy of the base capture, beside its run's evidence, that lacks the first case whose head rows the base holds while other base cases still claim its variants.
It must fail `writer-compatibility`, and its `seed-fault-observed` passes only when the copy lacks that case, the published slot still holds it unchanged, and the comparison found the base lacking it.

Before judging the head, `writer` and `backfill` take the integration-base and pinned-production producer captures of the build, made with the same head catalog and driver.
Each capture is held to its release's producer inventory.
The build records with git, in order, the release's own `audit_writer_test.go` (the integration base's at the base commit, and the pinned image's at the commit its `org.opencontainers.image.revision` label names), the file at each commit of `origin/main`'s first-parent line that changed it, oldest first, and the head's.
The driver holds the capture to the first of these files that declares `everyAuditRow`, as its Go parser (`writerCatalog`) reads it: the release's own, or for a source that predates it, the stand-in of the earliest commit of main that declares it, or the head's own while no commit of main does.
A file that names `everyAuditRow` only in a comment or a string declares none, and the next file is read.
A release commit the checkout lacks is fetched from origin with a plain `git fetch`, with no depth, since one would cut the history of a whole clone; in a shallow checkout the build then fetches main's whole history without file contents, so no earlier commit's file goes unread.
A missing label, a commit git cannot read, a file it cannot read or parse and an incomplete history of main are UNKNOWN.
The release manifest's `inventory` records the release commit and each file's origin (`own`, `earliest-main` or `head`), commit and SHA-256; each capture and the head's evidence record the release commit, the commit of the file the driver chose, its SHA-256 and its origin.
A capture is complete when every flow passes, ending or stopping at a step its release's own route refused with a 4xx answer, and its rows claim every variant that both its inventory and the head's catalog name.
A variant whose producer needs a schema object newer than the oldest release the scenarios face (`everyAuditRowNeeds` beside `everyAuditRow`, today `policy.changed` needing `policy_revisions`) binds a release only when its database held that object.
Each capture records which of those objects its release's database holds once the release's broker has migrated it, read from `information_schema` (`schema_objects`), and a capture without that record is refused and captured again.
While a step's action runs, the rig keeps the release's last answer to the operation running: its front's broker answer, CLI and browser requests included, and the airlock proxy's own answer to a CONNECT or, when the upstream service saw no request, inside the tunnel.
Only a capture stops a flow there, at a failed check bound to that answer: a status check to the answer it judged, a CLI run's exit to the run's own requests, and the browser to the answer it received; the step records that refusal as its case.
An answer a check accepts, such as refresh reuse's expected 400 or release-recheck's refused value, is never a refusal, and a database wait, the `revoke-dispatch-signins` subcommand and setup outside a step have none.
A flow that stops otherwise (a failed expectation, a transport error, a 5xx answer, the front's own 502 or a crash), or that ends after a failed expectation, fails `writer-compatibility`, and the capture is never published.
Each release's slot has a lock (`flock`), which a run takes before it looks at the slot: of runs of one build beside each other, one captures and the others wait for it, so a build captures each release once, and again only after a capture that failed.
The run that holds the lock and finds no slot captures the release in its own `captures/base` or `captures/previous` evidence directory, and publishes the passed corpus into the build's `captures` directory by one atomic rename.
A run reuses that corpus only when its record names the release's manifest source, binary hashes and recorded inventory files and this run's catalog and driver hashes, and the corpus still hashes as recorded, is a complete version-2 corpus that records its schema objects and names the same source, broker and catalog, the release commit and one of those inventory files; that run's evidence directory then holds `reused.json`, naming the corpus it used.
A failed or incomplete capture is never published, and the build clears its `captures` directory, so no other head's capture is reused.
Each corpus records the actual broker hash, source commit or image digest, SQL and explicit identity/time substitutions.
Partial captures are normalized too.
Normalization preserves absent versus null fields, primitive types, array order and SQL timestamp spelling.

The comparison matches cases by name.
A release holds a head row when its inventory names, or its own capture claims, every variant the row claims, never an inventory variant whose schema object its database lacked.
Under a stand-in, a head row the release does not hold leaves nothing out and makes that release's comparison UNKNOWN, in a case the release lacks as in one it has, but for a row the release cannot have written for want of its schema object, which it left out.
Under its own inventory, the release's rows of the case align with the head's in order: each head row the release holds takes the release's next row, and each other head row pairs with the release's next row of its kind and site, which both leave out, or takes none, a row the release never wrote.
Every release row is taken, a head row pairs only with a row no held head row needs, before or after it, and no value decides the alignment, so a held row that changed is compared with the row it takes.
A head row that one release alone holds equals its aligned row there; the head rows both releases hold equal, together, the aligned rows of one release, the same one for the whole case, and a case both hold whole equals one release's case.
A release may lack a case only when it holds none of its head rows and its own route refused an earlier or the same step of that flow; coverage of the same variant in another case never stands in for a held row.
Each case's evidence records, for each release, the held, paired and unheld head rows, the refusal, and the release the rows both hold equal; no file of expected differences is read or written.
The comparison retains differences between the two releases and refuses a head self-comparison.
Existing real captures can be supplied with `--compat-base FILE` and `--compat-previous FILE`.
Neither capture can replace the other.

To generate captures separately, use the built binaries and the head's catalog:

```bash
bash packages/envoy/scripts/audit-check.sh writer \
  --binaries "$TMPDIR/audit-build/base/head" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --writer-catalog "$PWD/packages/envoy/internal/cipher/store/audit_writer_test.go" \
  --capture-baseline "$TMPDIR/audit-evidence/captures/base" --out "$TMPDIR/audit-evidence/capture-base"
bash packages/envoy/scripts/audit-check.sh writer \
  --binaries "$TMPDIR/audit-build/previous" --driver "$TMPDIR/audit-build/driver/cipherd.test" \
  --writer-catalog "$PWD/packages/envoy/internal/cipher/store/audit_writer_test.go" \
  --capture-baseline "$TMPDIR/audit-evidence/captures/previous" --out "$TMPDIR/audit-evidence/capture-previous"
```

Capture-only mode runs producers without the head's source, atomicity or reader assertions, held to the inventory its binary manifest records.
It cannot pass with a missing claim of that inventory, a flow that failed or stopped other than at its release's own 4xx refusal, a fatal error or a skip.
It does not run causal controls or claim the old binary has the expansion.

`judged` uses the real CLI and broker judge with a deterministic model endpoint.
It observes absent, false, true and `"unknown"` applied values through SQL and the unchanged `lib/judged.sh` readers.
The shared PostgreSQL relay loses the targeted COMMIT answer and, separately, the landed-read answer.
A confirmed landed approval leaves its true decision row without a duplicate LogJudged row.
The published typed judge/request boundary compiles with the driver.
Renaming `applied` must fail `judged-consumers`.
Serializing false as a string must fail `judged-applied-types`.
`judge-check.sh` sources the same SQL/jq library.

`redaction` (check `c-caller-text`) starts the pinned previous broker and inserts immutable legacy rows on its schema.
It then runs the tested broker's real `migrate` command and boots that broker on the same database.
Request reasons, call reasons, commands and model answers carry synthetic known-shape credentials.
Release values of seven, eight and more than eight bytes, a JSON value, overlapping values and clipped command arguments test the exact-value boundary.
The scenario reads the stored detail and facts, the grant-log API, the grant-log and release log lines, and the objects the real exporter writes to a Cloud Storage stand-in.
One legacy credential crosses a 4-MiB fragment cut of an exported row.
The original signed request, authority reason, canonical record, its hash and its events must not change.
Evidence records counts and booleans only, never the synthetic values.
Skipping request-reason redaction must fail `redaction-request-reason`.
Returning legacy raw detail unchanged must fail `redaction-legacy-raw`.
Redacting the stored request reason must fail `authority-unchanged`.

`facts` (check `c-frozen-facts`) runs every producer of the writer catalog on the expanded schema.
An AFTER INSERT trigger evaluates the preceding grant-log join inside each broker transaction, at each append point.
Each stored facts value must equal that join, including handover events before and after the enrollment changes in the same transaction.
Later changes to requests, request secrets, enrollments and launcher credentials must not change stored facts.
Keyless credential kinds store `{}`, and a failed COMMIT leaves no facts.
With the pinned previous broker still serving, the real `migrate` command keeps the old relation, tuples and enabled append-only trigger.
Rows from before the expansion and rows the previous broker writes after it keep NULL facts.
The existing grant-log cursor, page size and one-hour settle rule do not change.
A probe transaction evaluates the installed `at` default, which must assign the transaction id before it reads the clock.
A marker transaction reads the clock and takes its id before the probe evaluates the `xact_id` default; the marker must still have a later id and a later time than the probe.
Computing facts outside the caller's transaction must fail `facts-at-append`.
An empty-object default for legacy rows must fail `facts-legacy-null`.
A bare `clock_timestamp()` default must fail `xid-before-clock`.
Without the pinned previous broker, every `redaction` property is UNKNOWN, and so is every `facts` property of a run that needs the legacy upgrade.

`backfill` (check `c-legacy-backfill`) drives the real `envoy-broker audit-facts backfill` command.
The pinned previous broker writes rows on the preceding schema, the tested broker's real `migrate` expands it, and the previous broker writes again after the expansion and after a generation rotation.
The current writer then adds explicit-empty and inline facts, which the command must leave inline.
The frozen facts must equal an independent migration-time join and hold no known-shape credential.
Every original audit row, request reason, canonical record and event byte stays unchanged.
Repeated and overlapping passes keep each first winner and its `frozen_at`; the grant-log HTTP reader and the archive's v1 bytes do not change.
A restricted fixture login with the serving rights is refused the side-table INSERT with SQLSTATE 42501, and a wrong passfile is refused at sign-in.
SIGINT and SIGTERM end a held batch within five seconds, and a deferred COMMIT refusal rolls back its whole batch.
The same command fills the partitioned form, and a byte-cut walk and a partition generation tie each finish on their first fresh count.
`backfill-copied-timing` expands the integration-base and pinned-production producer captures into a prior-schema corpus of 2,000,000 rows and 10,000 linked identities.
It copies that corpus with `pg_dump` and `pg_restore` into an empty database, then times a complete initial pass, an interrupted and resumed retry and a no-op repeat on the copy.
The dump omits planner statistics by default.
Before the independent facts oracle, it analyzes `audit`, `enrollments`, `requests` and `request_secrets` on the restored copy.
This preparation follows the writer and wide-fixture setup and stays outside every measured backfill pass.
It takes the same build's release captures as `writer` does, made once per build as above; `--compat-base` and `--compat-previous` supply existing captures instead, and `--writer-catalog` names a producer catalog other than the build's.
It runs `psql`, `pg_dump` and `pg_restore` of the server's own release, in a container of the image of the container `AUDIT_PG_SERVICE_CONTAINER` names, CI's PostgreSQL service, on the host network, or else from `PATH`; a password goes in their environment, never in an argument.
Its eight mutants must fail their declared properties.
The overwrite mutant disables the side table's append-only trigger so its repeated passes replace real facts and freeze times.
It checks `pg_trigger` before disabling the trigger, because redundant `ALTER TABLE` can wait behind another pass's held INSERT outside the batch's lock timeout.
The restricted-INSERT seed must fail `backfill-authority`; the deferred-COMMIT seed is a handled fault that must pass `backfill-batch-atomicity` after a real SQLSTATE 23514 at COMMIT.

`generation-lock` (check `c-generation-lock`) runs the real `envoy-broker audit-generation rotate` command against the real `audit_source_generation()` default.
A READ COMMITTED writer that holds an append when a rotation starts finishes in the predecessor generation, and a real `agent-secrets` request queued behind the rotation appends in the fresh one.
The rotation waits for its `audit` fence before it locks the registry row.
A REPEATABLE READ transaction whose snapshot predates a rotation fails with SQLSTATE 40001 and appends no row.
The catalogs show the default's `FOR SHARE` read of the registry row in a VOLATILE, pinned SECURITY DEFINER function, and the rotation holds the `audit` fence while it waits for that row.
A retry with the same UUID answers `already-active`, a sealed UUID is refused with exit 4, and neither changes the registry, the generations or the cursors.
A fence held past the five-second lock bound ends the rotation with exit 3 and changes nothing.
A release whose `grant.used` append waits on that fence until its request deadline gives the CLI no value, gives back both minted tokens and writes no row; the next release succeeds.
A plain snapshot read in the default must fail `rr-stale-snapshot`.
A generation cached outside the insert transaction must fail `rc-rotation-race`.

`partitions` (check `c-keep-rows`) applies the conversion `internal/cipher/store/testdata/audit_partition_by_month.sql` with `psql` under `ON_ERROR_STOP`, once at the default bound and once before an explicit past bound, each to its own database.
A real broker started before the conversion keeps serving after it, and the request connection it prepared before the conversion survives.
The driver judges the converted table with the store tests' own oracles (`internal/cipher/store/auditpartitiontest`): every source tuple, the shape, owner and privileges, the parent key `(at, id)`, the secondary indexes on every partition and the id sequence's state and next value.
The real writer, the grant-log HTTP reader, the backfill command and the exporter then run across history, month, default and later-created partitions, and the verifier finds every source identity in the archive once.
Every UPDATE, DELETE and TRUNCATE is refused on every relation, a later month whose rows the default holds is refused with nothing changed, and the backfill's frozen facts stay immutable.
Leaving out one partition's statement protection must fail `every-partition-refuses`, and a sequence reset below the retained ids must fail `sequence-progress`.
Two seeds run the head broker on a scratch copy of the conversion (`auditpartitiontest.SeededSQL`, which the store tests' controls apply too): one drops the parent's primary key and must fail `partition-parent-key`, and one drops the parent's `request_id` index and must fail `partition-secondary-index`.
Each records `seed-fault-observed` from the converted catalogs.
The per-case runner does not call `t.Helper()`.
For fatal errors, `failure-sites.json` therefore names the in-case call or the first callee not marked as a helper.
That site locates the failure without keeping its message.

`architecture` (check `c-component-file`) checks two surfaces apart.
The unchanged `architecture-check` binary judges the note set's validity.
Its package's test binary runs the coverage helper `TestNotesCoverPackagesChild` through `go tool test2json`, so no broker package imports the notes parser.
A front-matter path covers a package directory only when it equals that directory or is its ancestor at a slash: no glob expands, a backslash is no separator, and a file path covers no package.
A full `build` makes both binaries from the head and lists the inventory with `go list` (`GOWORK=off`) as directories relative to the source root.
The head manifest's `architecture` object records both binaries, the `go list` patterns, the inventory, the driver and the control manifest, so the scenario takes only `--binaries` and `--out`.
It needs no database, `BASELINE_SHA` or previous broker.
The script requires the helper's own pass event; a skip, a package pass or a missing event is UNKNOWN, and so is a run that judged no package.
The uncovered-notes seed removes from a scratch copy of the notes every path that covers `internal/cipher/audit` or `internal/cipher/auditexport`, and must fail `coverage` while the checker still passes.
The invalid-front-matter seed adds an unknown key to the front matter of a note that covers them, and must fail `validity` and `parse` before any coverage claim.
Each seed records `seed-fault-observed` from the scratch notes on disk and from the checker's and the helper's own output.

`export` (check `c-export-fence`) drives real brokers that export to a Cloud Storage stand-in with conditional create, each through a PostgreSQL relay of its own.
It holds a lower transaction open while a higher one commits, and the exporter archives neither until the lower commits or aborts; the committed rows appear once and the aborted row never.
Rows of escaped text cut batches by encoded bytes, and a cut inside one transaction resumes there; every object stays within 8 MiB.
Two contained 500m/1 GiB brokers drain a 25,000-row backlog and new ordinary rows within two minutes under the grant-log page bound (`api.GrantLogPageBound` pages building at once in each broker, a page past it refused after `api.GrantLogPageWait`), and a real CLI release succeeds.
For the whole of that case, the ordinary two-minute case and `export-large`'s judged case, every reader account (`exportReaderAccounts`, each a listed access-review caller with its own token and bucket) reads real pages of the period that holds the 8-MiB row from each broker at the admitted rate, a page every 200 ms, so the places stay full and pages past the bound wait or are refused.
The in-flight probe's and burst's pages stay inside an account's burst of 20.
Each ordinary burst offers three real pages and requires `min(effective bound + 1, 4)` active work backends per broker: two at candidate 1.
The separate tagged reader-resource burst also offers three real pages and requires four active work backends at bound 3.
Before the timed case starts, readiness waits for a full building-gauge sample from every broker whose scrape started after the paced readers started; probe samples and pre-run scrapes answered late cannot satisfy it.
All samples remain in the gauge history, and every sample in the timed case is still judged.
`page-bound-holds` holds, for each broker of those cases: every 100-ms `cipher_grant_log_pages_building` sample of the case reads the bound and none ever reads more, the samples at most a second apart; the relay never carries more page reads in flight at once than the bound, an in-flight probe at the load's start holding every page read that reaches it; each page past the bound answers 200 or is refused after at least the wait; and the 100-ms backend samples show four work backends active at once where the bound and the fill reach four, the evidence saying so with the bound where they cannot.
Its evidence names, for each broker, the reader accounts and the pages a second they offered it, beside the places-full samples.
`page-bound-refusal` holds every refusal at the bound equal to the broker's real account-bucket refusal, captured before the load by spending that broker's address bucket, in status, code, body digest and `Retry-After`, and the broker's `cipher_grant_log_pages_refused_total` rising by exactly the refusals its readers received.
A case whose samples, probe or reference refusal are missing, or where no page met the bound, is UNKNOWN for that property.
Ordinary rows go through runs, each one source operation that reads a bounded run of rows through one READ ONLY transaction and one NO SCROLL cursor, and a row above the run bound leaves its run for the per-row fill.
`drain-operations` records, for each confirmed batch, its discovery reads, caller fills and pure Window calls, runs and the rows they served or that left them, and per-row fill selections; it holds them to the DECLAREs each relay saw of each portal, and requires that the backlog's rows come through runs and that only rows above the run bound leave one.
A failed index create, a held upload, a crash between the object and the cursor's compare-and-set, and a lost create answer each leave the cursor unadvanced, keep no source transaction open over the upload, and reconcile the recorded index on restart with no new object.
The tagged `exportNetwork` rig retains three real page reads at their wire Execute, its actual held upload and pages waiting at the admitted rate.
A further real lag sample must acquire the released work connection and complete while the upload and pages remain held (`page-bound-before-connection` and `work-pool-release`).
Its saturation arm holds three real pages plus the actual lag sampler, then releases the upload.
The exporter must wait for work capacity and issue no compare-and-set on the request pool, while actual CLI releases continue.
The storage-failure case (`storage-failure-crash-replay-and-capacity`) bounds each wait for an exporter action at five minutes.
The test binary's remaining deadline, less its margin, shortens that bound when needed.
At the bound, the case records UNKNOWN for each property it still owes.
It owes all five properties at the failed index create and the held upload.
It owes `replay-reconciles` alone at the compare-and-set crash and the lost create answer.
The evidence records the exporter's rounds, source transactions, storage calls, snapshot horizon, xid holders, waiting locks and the broker's own database backends.
Each database read is bounded at five seconds. The later cases still run.
A loser of two different candidates validates the larger winner under a fresh coverage snapshot; archives of the wrong generation, wrong start, a missing local row, a malformed record, a bad digest or count, an unsupported version or a conflicting projection stop progress.
The scraped lag includes a committed row held behind xmin, grows while the bucket refuses creates and while a sample times out, and reaches zero only on a verified empty backlog; with no bucket, the enabled gauge is 0, the lag is absent and no storage request is made.
The real `audit-generation rotate` command times out at its five-second fence with no change, a writer queued behind a rotation appends in the fresh generation, a retry is idempotent and a predecessor is refused.
A second broker's round that starts while the first holds a source fill open selects a row committed in the meantime.
Ordinary rows with escapes, multi-byte text, nested objects, JSON null beside SQL NULL facts, empty objects and a redaction candidate, exported through runs, equal byte for byte the per-row projection the driver computes for each (`run-bytes-identical`).
A second PostgreSQL 18 server, a container of the pinned image or the one `AUDIT_SECOND_PG_DSN` names, holds a copied history whose transaction counter is below the copied ids: the sealed generation drains, old and new identities export once each, archive-only rows are reported without being claimed local, and a missed rotation stops that generation alone while releases continue.
Every live-client source transaction is READ ONLY, holds no transaction ID in 100 ms `backend_xid` samples, and ends within 10 seconds.
A premise judgment takes its read time as it is called and judges the source transactions that began before it, after waiting at most 11 seconds for each of them to end or pass ten seconds; the 100-ms sampler stops only after that wait, and a transaction still open more than ten seconds after its BEGIN is a violation.
The relay's statement list names four kinds, each held to a closed list of its own: `fill`, `run`, `discovery` and `sampler`.
A run holds BEGIN, the idle bound, one DECLARE of its NO SCROLL cursor, FETCH FORWARD, CLOSE and COMMIT or ROLLBACK, and no MOVE.
2,000 rows exported while the relay holds each run FETCH for 150 ms keep runs going for more than ten seconds, and the head's row and time limits end each run within the premise.
Its mutants must fail `once-across-histories` (no source generation in cursor selection), `sealed-drain` (sealed ids compared with the destination horizon), `held-xid-not-skipped` (the highest committed id as the fence), `replay-reconciles` (random index names), `skipped-rotation-diagnostic` (the rotation checks removed), `lag-includes-held` (lag of eligible rows only), `rc-rotation-race` (a writer generation cached before rotation), `source-xact-within-premise` (a source transaction held 11 seconds; a run with no row or time limit), `source-xact-no-xid` (a transaction ID assigned inside a source transaction), `run-bytes-identical` (a run that reads SQL NULL facts as an empty object), `backlog-drain` (no page-build bound), `page-bound-holds` (one page more than the bound admitted at once), `page-bound-before-connection` (a work connection taken before the page's place) and `page-bound-refusal` (a refusal at the bound with another `Retry-After`, not counted).
Its handled-fault seeds must pass `adopt-validates-identity` (an object of the wrong generation, or of the wrong start), `coverage-validation` (an object missing one local row) and `replay-reconciles` (the committed cursor rewound behind existing indexes, which reconciles each recorded index with no new object).

`export-large` (check `c-export-large`) writes its oversized `request.judged` row from the test, through one `store.AppendAudit` call, the broker's one audit writer, in one transaction of the fixture database.
The row's 2,000 entries are fixture data: each is a failed call with a distinct judge key, an error and a raw answer of 2,000 runes, and none is an observation of a model call; no judge, model stand or signed-request size takes part.
Its source state is real: before anything is timed, the real CLI asks for the 2,000 keys in one request, which stays pending, and the writer freezes the row's facts from that request, its enrollment and its secrets.
The case reads the committed row back and requires every entry equal to the prepared one at its place, the whole detail equal to the prepared event, the stored facts equal to its own read of that source state in the writer transaction, and an independent reference above 8 MiB.
The row is the one that transaction inserted, read in it by its own transaction ID; delivery is timed from the send of that transaction's COMMIT, which the server acknowledged and whose transaction ID `pg_xact_status` then reads as committed.
Two contained brokers must deliver it within two minutes of that COMMIT under `export`'s page load and ordinary releases; `page-bound-holds` and `page-bound-refusal` are judged there as in `export`.
A write, COMMIT or read-back that is not proved records UNKNOWN and ends the case, so nothing is timed from it.
A missing entry, facts or size precondition leaves `judged-over-8m` and the timed delivery UNKNOWN.
So does a source state that is not the intended one: a request that is not the CLI session's, is not pending, or does not name every key in key order.
The row's evidence holds counts and flags alone, and no detail text, request key or credential.
Its counts cover prepared entries, committed calls, distinct keys, failed calls with errors, and entries equal at the same position.
They also cover the committed detail's byte length, the frozen-secret count and the reference's length.
Flags report whether every raw answer has 2,000 runes, detail and facts match their references, and source state is correct.
They also report proved COMMIT and read-back, and whether every precondition holds.
A separately prepared valid legacy projection of at least 128 MiB, and fixtures with UTF-8 and JSON escapes, numbers above 2^53, long unmatched headers and an unterminated PEM block at end of input, reconstruct byte for byte against an independent reference, with redaction before fragmentation.
Indexes stay within 10,000 rows and 8 MiB, parts within 4 MiB and manifests within 512 bytes, and each source identity appears once whatever its fragment count; the real read-only verifier witnesses the reconstructed content.
Crashes after the source read starts, after some parts, before the manifest, after the manifest and before the cursor leave no partial progress and no manifest before every part, keep no source transaction over a held create, and the retry reuses the confirmed objects.
An uncertain part create, a conflicting part, an invalid row reference, two exporters with different candidates and an unsupported recorded projection version are each refused or reconciled without overwrite or progress.
A native source error injected through the relay after a confirmed fragment, at the first FETCH, a mid-scalar FETCH, the rewind MOVE ABSOLUTE, the FETCH after a backward reposition and the header FETCH, inside an unfinished PEM header, an AWS-shaped token candidate and an unterminated PEM block (fifteen per-row cells, four of them with their candidate's confirmed match bounds cached, and two more with the block's confirmed match bounds cached), is reported as that error, writes no manifest, cursor advance or unsafe byte, and a retry completes the byte-identical row.
So is one at a run's FETCH FORWARD, after the run projected an earlier row, inside each of those three states in a row below the run bound (three run cells): the run path reports it, no object is written, and the retry archives both rows byte for byte.
The corpus has twenty distinct cells: the fifteen per-row cells, the block's two more and the three run cells.
Only actual native statements count: `projectionFill.readSpans` answers replays inside its last FETCH window without SQL, so a same-window replay is neither a rewind MOVE nor a post-rewind FETCH.
The first FETCH, the mid-scalar FETCH and the header FETCH keep their coordinate placements in all three states, and the unfinished PEM header keeps its rewind MOVE ABSOLUTE and post-rewind FETCH inside its candidate.
`Projection.writeScalar` skips a confirmed match's bytes after its mark instead of reading them back, so the AWS-shaped token's and the unterminated block's rewind pair is placed in 8 MiB of plain text before the candidate, in the same string: a 1-MiB token followed by ` stop` (the `confirmed-token` rewind cells) and a 6-MiB block that ends the string (the `confirmed-block` rewind cells).
Those four cells require the real backward MOVE outside the last FETCH window, and the FETCH after it, after the candidate's one confirming native read run, and record the fill's native statements.
The block's two more cells put its own mark across the header FETCH's fill, and a later fill's first FETCH in that plain prefix.
A failed per-row fill's `audit projection fill` line holds the redaction state the pure projection kept where the error left it (`audit.Projection.RedactionState`): whether the current scalar's match bounds are ready, their start and end offsets, the number of bounded known-shape searches and the last search's origin, and a separate count of actual anchored regexp trials.
The search and trial observations contain only offsets and counts, never scalar bytes.
The bounded search skips to the shared credential literals in native pieces and tries the unchanged anchored regexp, including at a piece suffix that may complete a literal in the next piece.
Failed trials resume after their start, not their furthest read, so a failed header cannot hide a later token.
Dense candidates use the original unanchored regexp within the same bounded search.
A source-error search counts, and no trial is relabelled as an unanchored search.
Each cached cell requires those bounds ready and equal to its candidate's: one bounded search, from offset 0, for a block that ends its string, and two searches for the token, the second from the match's end, one match ahead, reading only the text after it.
The stand's count of created objects when the fault fires must not grow before the failed round settles, so no part or manifest was published after the failed read.
`confirmed-match-no-rewind` judges every backward MOVE ABSOLUTE of those twenty cells' injection runs and retries by its target native row, to+1: a row wholly inside a confirmed AWS-token or PEM-block match (`exportCandidateRows`' pieces) fails it, a row crossing the match's start or end and the rows of the FETCH after the MOVE are not judged, and an unfinished PEM header is no match.
A run cell judges the run's own trace, FETCH FORWARD with no MOVE, and a per-row fill of its candidate row should one occur.
A storage read error inside reconstructed bytes in each of those three states makes the verifier return that error and print no witness.
Its mutants must fail `no-partial-progress` (progress after the first fragment), `manifest-last` (an early manifest), `complete-content` (a truncated projection), `one-logical-row` (fragments counted as rows), `sentinel-across-cuts` (redaction after cutting), `positional-conflict` (a positional key accepted by existence), `source-error-not-eof` (a native error taken as end of input at the MOVE ABSOLUTE, the FETCH after a backward reposition, the header FETCH or a run's FETCH FORWARD), `confirmed-match-no-rewind` (a match's last and then first payload byte read back natively, past the lookahead, once its mark is complete) and `verifier-error-not-eof` (a storage read error taken as end of object).
Its handled-fault seeds must pass `witness-refused` (a removed or altered referenced fragment) and `source-error-not-eof`: the source error inside a scalar runs the three mid-scalar cells, and the replay error matrix runs all twenty.

`reader-resources` (check `c-reader-resources`) measures readers in contained brokers of 1 GiB and 500m with no swap, non-root, a read-only root and no writable staging.
After warm rounds it resets each reader's high-water mark through `clear_refs` and requires peak VmHWM minus idle VmRSS of at most 64 MiB through a complete export of a 128-MiB legacy row and a larger one, and of a 60-MiB row that lz4 stores below the run bound, every complete encoded native DataRow at most 512 KiB, and every ordinary release served; no other load runs in that window.
The measured 8,388,641-byte scalar rewinds more than 8,192 bytes inside one fill on one SCROLL portal, header counts and coordinates hold through end of input, and each complete row equals its independent reference on two reads.
Its `judged` group writes the oversized judged row as `export-large` does, with a source request and writer transaction of its own, before its export brokers start; two 1-GiB brokers then each read the whole row into an archive of its own, and each read and its contained verifier must equal the row's independent reference.
A missing row precondition makes that group's `judged-large-reference` UNKNOWN.
Each row is selected at most once per source operation (`one-selection-per-row`): each caller fill selects its row and portal once across every pure Window, and each run declares its NO SCROLL portal once, sends FETCH FORWARD alone and answers each row's header and spans once, through the replays of a run-served unfinished PEM header candidate while its run's cursor still reads the rows after it.
Each per-row projection reuses one lazily grown payload arena across caller fills, within the existing 16-span, 4-MiB payload bound.
Growth preserves earlier spans and clears the discarded backing array through its full capacity.
Before native cleanup starts, every fill clears the retained arena through its full capacity, including bytes beyond a smaller final FETCH.
No payload history, connection or native reader survives a fill.
The first run-replay row keeps its original 24,588-byte unfinished PEM candidate and adds three judged-call objects.
Their descriptor prepass crosses the 16-span native window, so the unchanged per-row oracle must observe a real backward MOVE on that same row.
These ownership rules do not establish an RSS or timing pass.
The contained proof must still meet the unchanged 64-MiB RSS delta, ten-second source and 512-KiB native-row limits.
A native source deeper than 10,000 verifies, and the malformed deep variants are refused as corrupt row JSON.
An injected error after a confirmed part leaves no manifest, progress or open source transaction, and the retry completes from the database.
A cancel during the first span FETCH reaches the server; the fill reports the cancellation with no output, and its backend is reused after a confirmed ROLLBACK or discarded, before the Store closes.
Orphans whose client is lost end within their bound plus 100 ms, the idle one by the transaction's own 30-second setting with the URL's timeout off; they hold no transaction ID and delay no export eligibility, and their RssAnon, RssShmem and lifetimes are recorded.
The idle-loss fixture uses the measured unfinished-header scalar to force a real backward MOVE after a full span batch, and loses only that argument-free, simple-protocol MOVE before it is sent.
Losing a binary FETCH at its Execute is not the idle fixture: its earlier Parse/Bind traffic can leave the backend active, so its lifetime does not measure the idle-in-transaction bound.
The tagged `connections` family keeps three real page reads in `work-connection-release`, beside the actual held upload.
A further real lag sample must acquire the upload's released connection and complete while those holds remain.

In `work-pool-no-fallback`, three held page reads and the actual held lag sample saturate all four work connections across the round's tick.
An ordinary CLI release must still succeed during saturation.
Source work on a connection outside those holders is a request-capacity escape and fails the property.
These rigs remain registered with the resource suite, so its source-transaction assertions cover them too.

After release, the first source statement or exact cursor CAS must show recovery within five seconds.
A bare READ ONLY BEGIN does not count because a lag sample sends the same statement.
The exporter can reuse a released page connection.
The held sampler connection does not count.
A missing recovery observation leaves UNKNOWN unless an observed failure already determines FAIL.
Recovery does not prove absence of earlier fallback.
Evidence identifies the first statement by kind, relay connection, backend PID and delay.
Late recovery still records these values.
The pre-release trace lists source statement kinds, in relay order, on every connection.
It covers ten seconds before the tick through release.
It includes connections that later became holders and can include the sampler's own statements.
These kinds do not prove that a statement belongs to the round.
The evidence contains no SQL text.

The tagged admitted burst keeps three real pages and an export fill active as four work backends in each of two brokers.
Ordinary releases still succeed.
A burst page beyond the bound answers only with its broker's account-bucket refusal.
Archive v1 preserves NULL facts after backfill.
The verifier runs under the same limit.
The live-source premise holds as in `export`.
Unsupported kernel metrics, such as a missing VmHWM, are UNKNOWN.
Its mutants must fail `native-piece-bound` (a whole 128-MiB native piece; a 256-KiB bytea in text/hex, which must pass `rss-delta`), `rss-delta` (the whole projection accumulated, and a run that decides eligibility by stored size, each of which must pass `native-piece-bound`), `source-error-no-progress`, `rewind-same-portal` (NO SCROLL), `one-selection-per-row` (a reselect on replay; a portal closed at each early Window return; a run that selects its current row again on a replay), `continuity-check` (an off-by-one MOVE ABSOLUTE), `no-source-during-output` (a portal kept across output), `uncertain-connection-discarded` (an uncertain connection returned; reuse without a confirmed ROLLBACK), `idle-orphan-bounded` (the 30-second bound omitted) and `archive-v1-immutable` (a backfill join, in the per-row source and the run's).
Its seeds rewrite a header count, which must fail `continuity-check`, and replayed bytes, which must fail `replay-reference-bytes`, and supply deep malformed variants, which must pass `deep-malformed-refused`.

`maintenance` proves preserved migration history, bigint/timestamp order, interruption and INVALID-index repair.
Only its real HTTP capacity arm uses the tagged target at bound 3: three real page consumers plus the actual held sampler, without an upload hold.
The independent token-redial, long boot, prior-serving and migration cases stay ordinary.
Its three test-page-bound refusal properties drive isolated actual ordinary/tagged binaries on memory, Kubernetes and every registered nondevelopment store.
The ordinary-build rows include an explicit override equal to the normal compiled bound.
Each guard-removal control must fail its own property through acceptance or database access, while the other two properties pass.
An unrelated startup or parser failure is UNKNOWN.
The refusal helper's parallel rows join before the driver records properties or scenario completion.
Each guard needs its exact row count: two ordinary, one cluster and one for every registered nondevelopment store.
Missing or extra rows leave it UNKNOWN, even when an observed sibling accepted the override or reached the database.
A serving boot leaves a pending concurrent-index file unexecuted and unrecorded, and a failed or interrupted build stays unrecorded.
It holds a real concurrent build beyond 300 seconds while the pinned previous broker serves within its existing startup bound.
That broker starts once the builder's `pg_stat_progress_create_index` row shows the scan phase; one 300-second bound covers its health 200 and an authenticated route, with the route's login and enrollment.
Each of those requests runs under that bound, and a failed request is a recorded status or failure kind, so the scenario still reaches its final index, version, process and SQLSTATE checks.
`old-boot-lock-observations` samples `pg_locks` and `pg_stat_activity` every 20 ms from the builder's start until the concurrent statement ends, at its version record or by an end of its own a sample sees (an error, a deadlock among them, or the builder's backend gone), which the evidence records as `statement_end`.
A monitor that stopped while the statement still ran leaves `old-boot-lock-observations` UNKNOWN.
While the concurrent statement runs, a sample with the builder's granted key `8330001` or the old boot waiting on it fails, as do a change of `pg_stat_database.deadlocks`, a reported `40P01`, and a `55P03` other than a retried version-table step that later succeeds.
A gap above 100 ms, a failed sample query or no sample of the concurrent statement makes both race properties UNKNOWN, even beside such a failure, so that run never catches a control.
It also checks work-pool capacity and authentication, idle context-aware runner retries, exclusion and uncertain-unlock backend disposal.
The closed numbered set's concurrent files `0061` and `0062` are built on head only by explicit `migrate`, under `8330002`, the key the merge-base release's serving boot builds them under.
`closed-set-builder-exclusion`, `closed-set-idle-retry`, `runner-lock-order` and `old-boot-progress-unrelated-build` read both runners' statement records through `ciphertest/pgrelay`, which keeps Bind parameter values of version-table inserts alone, and `pg_locks`/`pg_stat_activity` samples every 20 ms; a gap above 100 ms makes the property UNKNOWN.
Each monitor records every gap that leaves its observation UNKNOWN (`gaps_over_bound`, and `sample_gaps` over each closed-set property's window), split into the send, the server's time and the return, with the test and PostgreSQL containers' `cpu.stat` and pressure totals; it decides no verdict.
`TestEachInjectedStallLandsInItsPartOfTheGapRecord` stalls the monitors before a send, in the server's statement and behind a lock on `broker_schema_migrations`, and requires a record over each stall that holds it in its own part.
The busy-process case runs only where `AUDIT_SAMPLE_GAP_REQUIRE_CPU_QUOTA=1`, which the `route.sh` that runs the proof's Job sets, and fails there without a usable quota.
A CI leg gives a test no such quota, and the database-skip count of `cipherd_multiprocess_test` refuses a skip, so the case is not run there.
Its capacity case starts the broker with its audit export on against the Cloud Storage stand-in and holds every work connection with real work: the bound's grant-log pages, blocked on the audit table's lock, and a lag sample, timed to a tick with no export round, held at its wire Execute through a relay; an authenticated request must still be answered, and every page and the sample finish once let go.
After a password-authenticated role's token changes, the first token is refused with 28P01 on the work pool's route, and each of two held new work backends mints and signs in with the changed one.
The disposal target holds the real command's result writer before deferred `Store.Close`.
Outer cleanup therefore cannot hide a backend incorrectly returned to a pool.
Runner A of the two-command proof is the same kind of target, compiled from the probe source.
Its writer holds it after it reports every migration applied, which it does only after
PostgreSQL acknowledged its unlock, so the proof reads A's builder backend still alive without
the runner class before the connection closes.
Every mutant gets its own compiled target from its retained source, never the head driver's Store.
The previous serving broker is the one production runs during the roll: `build` reads the
immutable image `testdata/audit-previous-broker-image` pins for the selected platform, with `crane`
where it is on `PATH` (the CI target declares it) and else with `docker`.
It reads that image's OCI source repository and revision, verifies the local Git commit, and
retains `git archive <revision> packages/envoy` as `previous/source.tar` and an extracted source root.
It extracts the broker from the inspected image config, not from candidate head.
`previous/manifest.json` keeps the existing image, platform and binary fields; `binary.head`
is the actual OCI revision and `binary.source_root` is that release's archived source.
It also records the image config digest, source repository/revision, archive SHA-256 and serving-main SHA-256.
The checkout must already hold that source commit; the script never fetches it or tries another registry.
A missing runtime, failed extraction, missing OCI provenance or unavailable source produces
`available:false` with a reason and an empty `AUDIT_PREVIOUS_BROKER`.
The scenario takes the verified extraction as `--previous-broker`.
Without it, `old-boot-during-index` and `old-boot-lock-observations` are UNKNOWN, never a pass.

`locks` drives both releases' actual flows for all ten deployed advisory classes and proves `TryHold` is nonblocking.
The `mixed-migration` row runs the merge-base release's serving boot and the head's explicit
`migrate` on pending closed numbered concurrent files.
It observes repeated idle tries with no open transaction, snapshot or advisory waiter, rather than
requiring a blocked `pg_locks` waiter.
Explicit migrate holds the canonical `MigrationRunner()` class for its whole run and takes
`MixedMigration()` (`8330002`) second only across each shared `0061`/`0062` check, build and record.
The merge-base release's serving boot builds those two under `MixedMigration()` when still pending;
head's serving runs no migration, so only `envoy-broker migrate` builds a timestamped concurrent file.
The explicit runner acknowledges the compatibility unlock before unrelated index or initialization
work, so a merge-base boot can progress while that later work runs.
The template case runs each release's real bootstrap on `postgres` under a fresh login.
The onepassword-budget row runs each release's own `onepassword.NewBudget` spend over that release's real store, in a test executable.
Head and no-DDL baselines use their explicit migration command.
A historical boot-migrating baseline uses its actual serving boot with the migration LOGIN and startup `cipher_migrate`.
The evidence records that historical authority and does not call it restricted-role compatibility.
Head serving remains restricted while the other release's migration key is held.
`schema` checks the baseline's health, enrollment, request and renewal on head's schema.
Both reuse the existing baseline builder.
CI's change base is `.github/scripts/edited-migrations-base.sh`'s answer, which each test leg
exports as `LEGION_BASE_SHA`; the scenario modes take it as `BASELINE_SHA`, and the build takes it
as `--integration-base`.
A dispatch on main must supply `migration-base`; without it, selection fails rather than comparing HEAD with itself.
This lock/schema identity is separate from the shared audit harness's pinned previous-serving
image, whose exact digest remains in `testdata/audit-previous-broker-image`.

`previous-release` runs `TestThePreviousReleaseServesOnTheExpandedSchema`: the `BASELINE_SHA`
broker, from the same builder, creates and fills a database through its own schema path (its
explicit `migrate` where it has one, else its serving boot), head's explicit `migrate` expands
it, and the same baseline binary serves it again.
`previous-release-routes` holds the baseline's health, the renewal of its earlier enrollment, a
request whose repeat reuses its grant, that grant's release and revoke, and a refused release
after the revoke.
`previous-release-legacy-lifetime` holds two requests moved before migration 0013: the baseline
still reuses the legacy grant with its expiry and joins the legacy pending request, version 13's
applied time stays, and each row's stored `lifetime_seconds` is the same before head migrates,
after it migrates and after the baseline serves.
The fixture initializes the historical schema through its migration LOGIN with the startup
`cipher_migrate` owner, and head's explicit command uses its prepared migration LOGIN.
Before head migrates, only a historical schema without serving data rights or an immutable
baseline that still migrates at serving boot uses the fixture's administrator for baseline data
operations.
After head migrates, a no-DDL baseline uses the restricted serving LOGIN; only an immutable
boot-migrating baseline retains administrator authority.
The run records these schema, before-head and after-head authority classes.
Lock/schema baseline rows use the same source-based boot classification, never a retry of a
failed serving LOGIN as administrator.
These historical administrator cases prove the retained route/schema assertions, not
restricted-old-login compatibility with a released no-DDL image.
Its control, `previous-release-rewrite-legacy-lifetime`, adds a migration that rewrites that
stored lifetime.

`startup` runs `TestAuditRuntimeStartup` against the head broker with no migration, DDL or
migration lock at serving startup.
`serve-runs-no-ddl`: after head's explicit `migrate`, an administrator's `ddl_command_start`
recorder, calibrated by one no-op DDL statement, counts no DDL attempt of head's marked serving
session while head answers health and an authenticated request and release.
`serve-takes-no-migration-lock`: head serves while another backend holds the migration key in
a transaction, and again while one holds the explicit runner's session class.
`serve-version-gate`: head refuses, before it listens and with no version row written, an absent
or empty version table, a missing newest id, an interior hole, an incompatible identity or
applied text, and a pending id beside incompatible rows; it serves on additional versions and a
nameless row without writing them, and an accepted-replacement build serves where the same
build without its declaration refuses.
`previous-release-compat` runs the `BASELINE_SHA` broker on the head-expanded schema.
`rollback-image-compat` runs the unmodified broker that `--previous-broker` names on head's migrated schema.
Before executing it, the driver requires the adjacent manifest, verifies the binary and archive
hashes, checks the archive's commit against the OCI revision, and verifies the retained serving
main against that archive.
It reuses the baseline's archived-source parser to classify serving boot.
A source-proven no-DDL image uses S, the restricted serving LOGIN.
Only a source-proven immutable image that migrates at boot uses explicit historical A, the fixture administrator.
The evidence records source/image/binary identity, boot classification, selected authority,
health, authenticated operation, process stop and version-row observations.
There is one start, with no retry as administrator after an S failure.
Historical boot DDL stays outside head's no-DDL assertion.
This retained route/schema case, especially its historical A branch, is not the compatible
released no-DDL old-login proof.
Without the flag the property is UNKNOWN; missing or inconsistent provenance fails setup before
the previous broker starts and leaves the observation unjudged.
Its controls restore boot migration (`startup-restore-boot-migrate`), restore the migration
locks without DDL (`startup-restore-migration-lock`), and judge only the newest embedded version
(`startup-drop-subset-guard`); each must fail its one property.

The build records each binary's digest, flags and actual source root.
The generic runner passes head `.broker.source_root` or the control's `.binary.source_root`
as `AUDIT_SOURCE_ROOT`; controls read their own retained source, not the driver's checkout.
Local callers without supplied binaries share one fallback build until `cmdtest.Main` ends.
Children inherit `AUDIT_BINARIES`, so generic fixtures reuse the supplied broker instead of building an unused head.
Copied probe modules omit only `internal/cipher/proxyrules/lean/.lake`, as the control build does,
and keep each symbolic link as a link.

The control manifest holds code mutants and seeded faults.
Patches name their retained mutated source and binary.
Seeds use the unchanged head source identity and hash.
Each seed declares its check, seed id, must-fail and must-pass properties.
The runner clears `AUDIT_SEED` for ordinary head and patch runs.
`TestEveryRequiredAuditControlIsDeclared` holds a literal bidirectional inventory.
Every seed must pass `seed-fault-observed`, based on observed injection and execution, not its selected name alone.
A seed without must-fail properties must prove the head's declared handling.

`reader-resources` runs five head groups: fixtures, source-failures, orphans, connections and judged.
A shared property fails if any group fails, passes only if every group passes, and is UNKNOWN otherwise.
Controls run only after every head property passes.
Export and reader-resource children have 30-minute hang guards.
Export-large and backfill children have 60-minute guards.
CI runs `backfill`, `export`, `export-large` and `reader-resources` each in a Bazel target of its own, below.

Head runs every required property of its mode.
A control runs its declared fail/pass properties through the same driver.
A completed causal assertion failure still records `scenario-complete`.
A patch or an assertion-fail seed is caught when each must-fail property fails, each must-pass property passes and its test fails.
A handled-fault seed is caught when each must-pass property passes and its test passes; a handling property that fails after its fault was observed fails the check.
A seed whose `seed-fault-observed` did not pass is UNKNOWN.
A fatal setup error, panic, skip, unrelated failure or missing observation cannot count as a caught control.
A refusal by the product's own parser, or a substitute error a property forbids, is that property's own PASS or FAIL; only the harness's failure to read its own evidence is UNKNOWN.
The retained evidence contains normalized producer rows, safe identities, counts, statuses and non-Output test2json events.
It contains no raw process logs, requests or credentials.
The one Output line kept is the work-pool redial test's structured observation, and only its allowlisted fields: backend process ids, the SQLSTATE that refused the first token, and each new backend's fresh mints and sign-in method.
CI runs the scenarios as Bazel test targets of `packages/envoy/cmd/cipherd/BUILD.bazel`, each outside the Bazel sandbox, with the host go, the checkout's git history and network access.
`cipherd_audit_scenarios_test` runs the scenarios of `_AUDIT_SCENARIOS` (every mode but the four below, `previous-release` and `startup`) against the Postgres the target starts.
`cipherd_audit_backfill_test`, `cipherd_audit_export_test`, `cipherd_audit_export_large_test` and `cipherd_audit_reader_resources_test` each run one scenario of `_AUDIT_SERVICE_SCENARIOS` against the job's PostgreSQL service instead (`external`, so it inherits the job's server URLs), with that service's container id in `AUDIT_PG_SERVICE_CONTAINER`, which `.github/workflows/ci.yaml`'s test legs export.
`cipherd_release_scenarios_test` runs `TestAuditRuntimeStartup` and `TestThePreviousReleaseServesOnTheExpandedSchema` of `_RELEASE_SCENARIOS` against the Postgres the target starts.
`cipherd_multiprocess_test` runs the package's other multiprocess tests in the sandbox and skips every scenario of those lists.
Each of these targets is tagged `merge-group-placement`: it runs on merge groups, the daily run and dispatches, never on a pull request.
Each reads the network and the checkout, so Bazel never answers it from a cached result.
Under Bazel the evidence goes to the test's undeclared outputs, which the CI leg keeps with its
`test.log`, unless `AUDIT_EVIDENCE` names a directory.
A passing redial row without that line is UNKNOWN.
Each child's `failure-sites.json` names, for each test that failed, the `file:line` that each of its own output lines begins with and none of their text, so a failed setup step can be found in the source.
A failed export round reaches the evidence only as its class: its SQLSTATE, one name from a fixed list, or the pure projection's own fixed code.
The batch's refusal of a row that does not follow its last position is `batch-position-` and how the row's position stands to the batch's (`same`, `behind` or `ahead`, which leaves a row of another generation), then the two phase letters, and keeps neither position.
An error no class names is `other:` and its lowercase words, with every quoted value, number and word holding a capital letter, a digit or other punctuation dropped, so the class names the failure and keeps none of its values.

Exit codes: 0 means all required observations passed and causal controls were caught.
1 means failure, 2 means usage, and 3 means unjudged work.
`audit-check.test.sh` tests the shared parsers without a broker, database or build.

## fresh-broker-check.sh

The real-process proof of each fresh-database broker launcher: the launcher runs from its own
create-database step on real PostgreSQL with the broker built from the tested source, and the
script judges what its processes and its database did.

```bash
TEST_PG_DSN="$LEGION_TEST_PG_DSN" bash packages/envoy/scripts/fresh-broker-check.sh \
  --source-root "$PWD" --artifacts "$TMPDIR/fresh" --launcher dev-broker --control none
```

`--launcher` is one of `dev-broker`, `dev-airlock`, `dev-stack`, `callout`, `dispatch-e2e`,
`ci-results`, `fleet`, `solo`, `restricted-member`, `media` and `approve`.
`--control` is one of three:

- `none`: the launcher as it is. Its explicit `migrate` succeeds before its first serving
  process, every serving process answers health, one representative operation of the launcher
  succeeds, and its stop leaves no process and no database behind.
- `omit-migrate`: a scratch copy of the source under `TMPDIR` with only that launcher's
  `migrate` call removed, and the edit must change the file. The real broker exits nonzero before
  it listens, naming the first missing embedded migration, and no stack becomes ready.
- `fail-migrate`: a scratch copy whose launcher first plants an incompatible recorded identity of
  version 1 in the database the launcher created. The real `migrate` refuses it, no serving
  broker process starts, and the stop leaves nothing behind.

The tested broker is built once from `--source-root`; a launcher with a prebuilt-binary option
(`DEV_BROKER_BROKER_BIN`, `dev-stack.sh --binaries`, `DISPATCH_E2E_BROKER_BIN_DIR`) runs that
build, and every other launcher builds the same source itself.
Nothing stands in for the broker or its `migrate` command.
PostgreSQL is `TEST_PG_DSN`, else `BROKER_TEST_DATABASE_URL`: a missing DSN is a usage error,
never a skip, and the live sessions database is refused.
No argument, result row or artifact holds the DSN.
It prints one `PASS:`, `FAIL:` or `UNKNOWN:` line per observation, one per replica where a
launcher starts several, then a summary line, and writes `<artifacts>/<launcher>-<control>.json`.
Exit codes: 0 means every row passed; 1 means a row failed; 2 means usage; 3 means no row failed
and one could not be judged.
The `media` row needs passwordless sudo, `unshare`, `setpriv`, Playwright's Chromium and a
loopback database; without them it is UNKNOWN, never a pass.
No CI job runs it.
`internal/textcheck`'s `TestEveryFreshDatabaseBrokerLauncherHasAnExplicitMigration` requires that
each fresh-database launcher migrates before its first serving invocation and that this script
accepts its name.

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

To use prebuilt `listener`, `natsd` and `fixturebuckets` executables instead of building them,
pass `--binaries <directory>`.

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
stopped on exit with the listener and the two fake clients. CI runs
`//packages/envoy/scripts:e2e_local` in a `test-arm64` leg of `.github/workflows/ci.yaml`
with Bazel-built binaries and the pinned Bun install, in a sandbox with no network, so
Bazel reuses its result until a file it declares changes.

## e2e-merge-state.sh

Proves on the real listener and the real `envoy-dispatch` that a session subscribed to a pull
request's topics gets one conflict event when a push makes the pull request's head conflict with
its base, none while GitHub reads it mergeable, and none twice for one head
(`internal/mergestate`). It starts the stack `e2e-local.sh` starts (natsd of this checkout's
build, fixturebuckets and the listener with the GitHub webhook route), Dispatch with its
merge-state reader on a database of the run's own, a GitHub stand-in (`e2e-merge-state.ts
github`) and a session that takes its messages from its own durable consumer
(`e2e-merge-state.ts session`).

```bash
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  packages/envoy/scripts/e2e-merge-state.sh [--out <dir>] [--listener-bin <path>] [--dispatch-bin <path>]
```

`packages/envoy/scripts/e2e-local.sh --merge-state` runs the same script.
`LEGION_TEST_PG_DSN` names a loopback PostgreSQL with pgvector, where the run creates a database of
its own and drops it at the end, and the checkout's Bun dependencies must be installed.
Dispatch reaches the stand-in through `DISPATCH_GITHUB_API_BASE` with a throwaway App key the run
generates, under `DISPATCH_DEV_SIGNIN=1`, whose boot refuses a GitHub base that is not loopback.
The stand-in verifies each App JWT against the key's public half and each installation token
against the tokens it minted, serves the installation catalog the reader resolves a subscribed
topic through, and answers the GraphQL merge-state query with the head, base and `mergeable` the
run sets.
The webhooks are signed with the run's secret.

Each step prints `== <step>` and `ok <step>`, or `FAIL <step>: <why>` and ends the run:

- `first-read`: the session subscribes to `notifications.github.<owner>.<repo>.pr.<n>.>` and the
  listener's scan owes the pull request its first read.
- `mergeable-true`: a push to the base answered `MERGEABLE` is read, and no conflict event reaches
  the session in a whole confirmation window.
- `base-conflict`: a push to the base answered `CONFLICTING` gives exactly one conflict event of the
  head, after two `CONFLICTING` reads at least `mergestate.ConfirmWait` (a minute) apart.
- `same-head`: a second push to the base with the same head is read, and no second event comes in a
  whole confirmation window.
- `new-head`: a `pull_request` synchronize to a new head that still conflicts gives exactly one
  more event, of the new head.
- `durable-consumer`: the session's consumer is the durable `s-<session id>`, it acked both events,
  and the stream stores each on the session's own subject.
- `stand-in-auth`: the stand-in refused no App JWT and no installation token of Dispatch's.

No setting shortens the confirmation, so the run waits at the code's own timers: its fixed waits
alone are two 90-second quiet windows and two confirmations of at least 60 seconds each.
`--listener-bin` and `--dispatch-bin` run other builds, for a control against another commit.
The evidence stays in `--out` (default a new directory under `$TMPDIR`): each process's log, the
stand-in's requests, the session's frames and offers, each webhook's body and answer,
`stream.json` and `phases.jsonl`, the seconds and times each step read.
The binaries, the App key and the NATS store go in a work directory removed at the end.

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
The `test-x86_64` legs of `.github/workflows/ci.yaml` run that target wherever a change reaches it.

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
fills the bucket, and continues it once the bucket is full. The listener logs readiness before
arming its self-health monitor's 30 s ticker and logs the monitor start afterwards. Those lines
bound its scheduled tick times: the rig begins a phase only when at least 15 s (`reread`) or
20 s (`interrupt`) remain before the earliest possible next scheduled tick. A phase whose
observation reaches that time, or logs a self-health failure or rebuild, is `INVALID` unless the
judge found a failure. A healthy tick's work can run late and is not itself logged. The polls stop
after each list has answered ten times past the judge's settle window following the read; a missing
post-settle answer cannot pass.

- `reread`: registers 3,000 `old` and 3,000 `both` sessions, then recreates the session bucket
  holding `both` with changed titles and 3,000 `new`, the interest bucket the same way with changed
  directories, and the session bucket again with the very records it holds (only its creation time
  changes). Each new bucket carries 100,000 delete markers among its records, so the read outlasts
  many list answers. Every `old` and `both` row must be listed until the read's completed
  `cache warm-up` line, a delivered row never goes back, and the list is exactly the bucket after
  it.
- `interrupt`: on a 21,000-record session bucket, stops NATS the moment the read of the new bucket
  begins (its `bucket was recreated; its cache is re-read` line), either with `SIGSTOP` until the
  scan times out (or the watcher ends) and then `SIGCONT`, or with `SIGKILL` and a restart
  (`--interrupt-by stop|restart`, both by default). Nothing may be removed until a later read,
  which the listener starts itself, completes and sweeps; the verdict names which incomplete
  outcome the log shows. The bucket is three times what NATS sends before the listener
  acknowledges more (2 MB, about 6,700 of these records), so the scan cannot end on what arrived
  before the stop. The `SIGSTOP` mode starts `listener-quick-reread`, a test build of the listener
  whose session registry ends a read that delivers nothing for 2 s as timed out and reads the
  bucket again 500 ms later (`-X main.sessionScanIdleBuild=2s -X main.sessionRereadDelayBuild=500ms`),
  in place of the production 10 s and 5 s, so the phase fits its 20 s before the next tick on a slow
  machine.
- `recreate-live`: recreates the session bucket under a running listener before the next possible
  self-health tick, so the tick cannot be what reads it, in two shapes: an old stream shorter than
  the new one, and one longer (the old bucket's records written three times). The old bucket has a
  30 s `MaxAge` (the listener adopts a bucket's), 3,000 `same` and 3,000 `chg` sessions, and `hb`,
  whose old record expires 3.5 s after the recreate; the new one holds `same` unchanged, `chg` with
  changed titles, 3,000 `new` and `hb` renewed. The recreate lands 200 ms after a watcher probe,
  leaving most of the two-second interval for the fill. NATS is stopped for 4 s from the watcher's
  `bucket was recreated under its watcher` line, so `hb`'s old record expires after the copy stopped
  following and before the read delivers its renewal. Each shape passes when the watcher logs that
  finding and completes the read
  of the new bucket before the tick, with no self-health failure or rebuild; every `GET
  /v1/sessions` answer lists every record of the old copy, `hb` included, until the read completes;
  none answered before a line says the copy stopped following lists records only the new bucket has
  while lacking others it held (a consumer nats.go moved onto the new stream resumes past the
  sequences the old one covered); and once the read and the fill are done the list is exactly the
  new bucket. A listener that finds a recreate only by the self-health tick's `Check` fails both
  shapes: in the longer one the finding comes only after the tick; in the shorter one the copy
  still follows when the old records expire, 8 s after the recreate, and its answers then miss
  `same` records. `refillrig recreate -fill-log` records when each record of the fill was acknowledged, so a
  read that begins before the fill is done is judged against what the bucket held. NATS can send
  2 MB before the listener acknowledges more (the push consumer's flow-control window); the 9,001
  records exceed that window, so the stop can hold the read back. A shape that is `INVALID` runs
  again on a fresh NATS and listener, up to three attempts in all, with a later attempt's evidence
  in `recreate-live/<shape>-attempt-<n>`. A missed window is never a
  pass, so another attempt changes no judgement. A `PASS` or `FAIL` on a later attempt says so and
  quotes the `INVALID` reason of each earlier attempt. Three `INVALID` attempts give `INVALID`, with
  all three reasons.
- `refuse`: a start on 40,000-record buckets, where every list answer is the refilling `503` with
  `Retry-After: 5` or the whole bucket and no gauge has a sample while its list refuses; NATS down
  past the 2-minute default stale bound, where both lists answer the refilling `503` and `/metrics`
  has neither gauge's sample, then a complete `200` within 30 s of NATS's return with both gauges
  equal to the lists; and empty buckets, which answer `200 []` and `0` samples. NATS stays down
  until each poll has answered ten times at least 5 s past the bound.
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

The Bazel target `//packages/envoy/scripts:e2e_refill` runs two shards: one runs `reread`, both
`interrupt` modes and `recreate-live`; the other runs `refuse`. Each shard checks that it recorded
every verdict assigned to it. The target is Linux-only because the script needs `setsid` and `flock`.
Each shard claims its own NATS loopback address; shard 1 uses the listener base port (19030 by
default), and shard 2 uses the next port, or the preceding port when the base is 65535. A direct
script invocation still runs all selected scenarios.

`--binaries <dir>` runs the refill rig, `fixturebuckets`, `loopbackhost`, the listener, `listener-quick-reread` and natsd of that directory, built from this checkout, and builds none of them, so the run needs no Go.
Without it the script builds each with the host `go` into `<out>/bin`.
With it, the script refuses, before it creates or removes anything, an `--out` that shares a tree with that directory: the same directory, one inside the other, or either reached through a link to the other.
`e2e-refill.test.sh` (`e2e_refill_test`) checks each of those refusals, and that disjoint directories pass, with stand-in programs and no NATS or listener.
`--listener-bin` and `--natsd-bin` run other builds, such as a listener with a planted fault. A
listener given with `--listener-bin` also runs the `SIGSTOP` mode of `interrupt`, at that build's
own waits (a 10 s scan idle timeout and a 5 s wait to read again in a production build).
The listener must log `self-health monitor started` after arming its monitor; an older binary that
does not emit it cannot supply the tick bound and the run fails.
A natsd given with `--natsd-bin` must honor `-a` and `-p`:
the run claims its address, passes it with `-a` at each start, and refuses a server that reports another host.
The evidence (each scenario's listener and NATS logs and every poll, one JSON line each) goes to `--out`
(default `$TEST_UNDECLARED_OUTPUTS_DIR/envoy-e2e-refill` under a Bazel test, else `$TMPDIR/envoy-e2e-refill`).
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
A registration the listener refuses with a `503` that says to ask again (one with a `Retry-After`,
or `consumer_error`) is sent again after the answer's `Retry-After` (a second where it names none)
for up to 10 s from its first refusal: a CI leg whose machine stalls for a few seconds under the
load of other tests gets that answer from a listener whose bus did not answer within the
registration's 3.5 s, and a plugin registers again after it. A registration refused past the 10 s
fails the run, as does any other refusal; the refusals of several stalls in one run do not, however
many they add up to. A run that sent any registration again ends with a line that says how many
and quotes the first refusal.

A full run takes about ten minutes. Its Bazel target, `//packages/envoy/scripts:e2e_refill`, runs
every scenario in the sandbox with `--binaries` on `:e2e_refill_binaries`, which Bazel builds, so
the remote cache serves its result while none of its inputs changed. CI runs it in a test-arm64
leg whenever a change reaches those inputs, and the leg keeps its evidence directory.

## check-session-consumer-list.sh

Proves on a real listener and a NATS server of its own (`internal/testnats/cmd/natsd`) that the
listener's session consumer sweep reads the stream's whole consumer list when the server reports
list positions as missing or as an unnamed stand-in, deletes the consumer of a gone session it
reaches with the floor that consumer stood at, deletes nothing it was not handed, and deletes
nothing when the list is refused. A clustered nats-server v2.15.1 reports each position of a list
page in `consumers`, `missing` or `offline`, and a consumer all of whose peers are offline as a
record with an empty name beside its name in `missing`; a read that counts only the answered
records stops at a page of missing names and asks the next page too early after a mixed one. The
listener asks each page after the first at the last position of the page before it, and the two
pages must share exactly one name, so a read whose count of the positions is wrong never adds up.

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
  listener's reads ask offsets 0, 255 and 510, each read whole; the stale consumer at 512, the only
  one it is handed, is deleted and its session's resume record holds that consumer's floor and the
  stream's identity; no missing consumer is deleted or given a resume record; every live consumer
  and the durable stand.
- `boundary`: the live consumer at position 100 replaced by a stand-in and reported missing, every
  position after 256 reported missing. The next offset is still 255 and the stale consumer at 256 is
  deleted with its floor recorded; a read that counts the stand-in's empty name asks 256, whose page
  shares no name with the first page, so none of its reads adds up and it deletes nothing.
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

## dev-postgres.sh

`dev-postgres.sh` refuses to start a stopped container created without `pg_textsearch.compress_segments=off`, and refuses a running one whose server reports that setting as anything but `off`;
it prints the commands to preserve its databases and move them to a container with the setting.

## dev-broker.sh

`dev-broker.sh` starts the local broker stack.
See `docs/site/src/content/docs/broker/guides/run-locally.md` for setup.
Without `DEV_BROKER_POSTGRES_URL`, the script uses the `dispatch-pg` container from `dev-postgres.sh`.
The broker script waits for TCP (`pg_isready -h 127.0.0.1`) before it creates its database.
The image's temporary setup server can answer on the Unix socket while Postgres's TCP port, which the broker connects to, remains closed.

`lib/rig-banner.sh` reads this script's banner, and `dev-stack.sh`'s and `dev-airlock.sh`'s, from the banner's own block of the log alone, once its last line is written, and refuses a log that holds the banner's first line twice.
`approve-check.sh` reads its `dev-stack.sh` banner through that reader but leaves `PATH` unchanged.
A refused banner stops that check with an `UNKNOWN` step: exit 3, or exit 1 if an earlier step failed.

`dev-broker.test.sh` uses stand-in `docker`, `psql`, `go` and `curl` commands.
CI runs this harness as `//packages/envoy/scripts:dev_broker_test` in the `test-x86_64` legs.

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

`POD_GITHUB_WRITE` is a pod's GitHub profile, as `GITHUB_WRITE` is a deployment's: a value token
of `GITHUB_WRITE`'s permissions on the owner `acme` (installation 8, which holds them), asked for
by the service the pod session enrols as, behind the kind `podgithub`, which binds `github.com`,
`api.github.com` and `uploads.github.com`. Its source is `AIRLOCK_POD_GITHUB_APP`, a copy of the
App tagged with that kind. With `DEV_AIRLOCK_PROXIED_GITHUB=1` the `github-tls` stand answers
them on 127.0.0.7:443, and the brokers are told that address for them and may dial them there;
`scripts/e2e/pod-airlock.sh` sets it and points the machine's own `/etc/hosts` at that address.
Without it the stack says nothing of those names, so a call through the proxy resolves them as
it resolves any host and reaches GitHub, as `airlock-check.sh`'s k7 and k9 do.
`DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME` (a Go duration, an hour unless set) is how long the GitHub
stand's installation tokens last; every route refuses a token 401 once its `expires_at` has
passed. The GitHub stand serves git over HTTP for each bare repository under
`AIRLOCK_GITHUB_GIT_ROOT`, a clone or a fetch to a token of `contents` at read and a push to one
at write, redirects a job's log to S by its address for a token of `actions` at read, and answers
every call it took at `AIRLOCK_GITHUB_CALLS_URL`, each credential named by its SHA-256 alone.

Options: `--keep-values` and `--no-kind`, the two negative controls
(`BROKER_AIRLOCK_TEST_KEEP_VALUES` and `BROKER_AIRLOCK_TEST_NO_KIND`),
`--idle-seconds N` (`BROKER_AIRLOCK_IDLE_SECONDS`; check k9's control sets 60),
`--one-broker`, and `--help`. A usage error exits 2, and so does a
`DEV_AIRLOCK_PROXIED_GITHUB` other than `1` or a `DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME` that is no
duration.

`dev-airlock.test.sh` proves the driver's own decisions behind fake binaries — the
work directories under `TMPDIR`, two brokers with the whole airlock block on one
database, each taking its intermediate from the `ca` stand on the one clock file, the stand's
policy given before the brokers start, the file of both roots, the profiles file in the kinds form
with every secret but the plain App behind a kind of it by its `proxy` tag, the `anthropic` kind as
the spec writes it and its two secrets tagged and bound, one front over each pair of ports, the
options reaching the brokers, the enrolment written beside the session key, the session's renewer,
the usage error, and the cleanup stopping everything it started — with no real Postgres, no network
and no Go build; CI runs it as `//packages/envoy/scripts:dev_airlock_test` in the
`test-x86_64` legs.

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
  a profiles file with a new host, at the generation after the stack's, before the stand's policy
  names it is not ready, and after the policy is applied the call to the new host succeeds. From
  that roll on, the stack's own broker, at the stack's generation, answers `503 POLICY_STALE`, and
  no step calls it. Its negative control is a broker with `BROKER_PROXY_TEST_RENEWAL_MARGIN=0s`,
  which at 5 days and 1 minute still signs with its first intermediate and logs no renewal.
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
clock file, the profiles file step 6 rolls onto (the stack's with the new host, at the generation
after the stack's), and a report
that evaluated nothing saying UNKNOWN. CI runs it as `proxy_chain_check_test` in the `test-x86_64` legs.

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
<store list> --config <descriptor> --against-config <descriptor>` on ten copies of the stack's
profiles file, each but the one that is no JSON at the head's generation plus one, as a changed
file must be. The store list is the fake store's tags in `gcloud secrets list`'s form, since a
profile with no `proxy` string takes its kind from its source's tag and the check answers 3
without them, and the descriptor, on both sides, is the one `envoy-broker policy-config
descriptor` makes of the stack broker's own settings, since the copies change the profiles file
alone and the check answers 3 at an equal generation without it; a descriptor the broker cannot
make, or one with no digest, fails the check there. The copies are a kind with no host,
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
theorem statements and their axioms, runs the comparison fuzz test for ten minutes
with a worker for each CPU the process may use (`go -C tools run ./models/cmd/models cpus`,
the count the models runner gives its own fuzz stage),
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
required inputs, fake broker rules, the k7 broker's profiles file at the generation after
the stack's and the policy of its hosts posted to the `ca` stand, store names, the name and
reason each nested
`agent-secrets` call asks with, and consumer results without starting a stack, k8's
broker start on its own, k6's login steps (the login, the command's exit status and
the removal of their directory, after a TERM too), k6's az wrapper with an az shim
first on PATH (a shim that looks az up on PATH again must reach the real az, not the
wrapper), `approve_record` against a `python3` stand-in of the broker's approval page: it must post back every `printed` and every signed `scope_digest` field of a page that prints two records, and the same helper without either is refused `403 PAGE_TOKEN_INVALID`; the page's `503 POLICY_STALE` answer, which `approve_record` answers 1 after one post and the run's `policy_stale_approvals` fails naming the record, and the same helper without that reading, which fails nothing; the file's own EXIT trap, run in a shell of its own under `set -euo pipefail` with a stand-in that is still running and one that has already exited: the shell must end with its own status, 0 or 1, must have stopped the stand-in, and must remove its work directory. It also runs `k47`'s readers (the kind, the broker's lines, the Admin API stand's and the exchange's records, the token search, the `--secrets-json` list and the two control edits) and `k8`'s copies, each at the head's generation plus one, its store list without a kind's proxy tags (`k8_untagged`) and its settings file (`k8_settings_json`) on fixtures, each with a control the reader must catch, and `k8`'s descriptor step (`k8_descriptor`) on a stand-in broker whose descriptor command answers, fails, or writes no digest, the last two of which fail the check; and it holds the verdict to exit 3 for a run with an `UNKNOWN:` or `DEFERRED:` property or none judged.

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
point at it. Its profiles file is the stack's with the consumers' kinds added, at the
generation after the stack's: its first load commits that generation as the policy head,
and from then on the stack's own brokers answer `503 POLICY_STALE` to every request,
decision and release, so every step after it goes through this broker. Before it starts,
the `ca` stand is given that file's hosts as its policy, as a deploy applies the pool's
issuance policy before a roll, and the broker is ready once it logs its intermediate: a
broker takes only an intermediate that permits exactly its own bound hosts, and one with
none completes no TLS handshake on its proxy port. `k5`'s control is a second stack under
`--keep-values`, `k6`'s a second stack under `--no-kind`, and `k9`'s a second stack under
`--idle-seconds 60`.

`k6` approves its own human-tier grant the way a person does: a pod session has no
operator, so the run signs in at the stack's issuer, which signs the approver in with
no page to fill, reads the request's page and posts the decision back with an `Origin`
header and each `printed` record and signed `scope_digest` the page printed, without which the
broker refuses the form `403 PAGE_TOKEN_INVALID`. `k9` runs each broker with `GOMAXPROCS=1`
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
builds. `dev-broker.sh` prepares and migrates its database with that binary's `database-rights`
and `migrate` commands, so the control's broker is a build of the current source with the profile
behavior from before dotted names put back, never a binary built before those commands. Such a
broker fails `p5`, `p6` and the two lines of `p1` that
want the namespace and the reason `github-app-by-name`. It reads no `namespaces` list,
so the control sets `DEV_BROKER_PROFILES_WITHOUT_NAMESPACES=1` too, which `dev-broker.sh` takes to
write the profiles file without the list and without `github.demo.app`:
`DEV_BROKER_BROKER_BIN=<current-source build with the older profile behavior>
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
hand too: as a session it trades the stack's pod token for a broker token. With
`AGENT_SECRETS_MACHINE_IDENTITY=kubernetes` and `AGENT_SECRETS_KEY_DIR` set, it proves
`key.pem` in that directory and stops before the trade when that file cannot be read or is
not a PKCS#8 P-256 key; otherwise it proves a fresh key. A `dev-stack.sh` banner exports
`AGENT_SECRETS_KEY_DIR` for a directory with no `key.pem`, so in that shell run the probe as
`callout-check.sh` does, under `env -i` with only the variables a trade reads, or unset
`AGENT_SECRETS_KEY_DIR` first. As a service it presents `--service-token-file`, and
`--no-credential` presents nothing.
`callout-check.test.sh` holds the verdicts to fakes, including the negative control:
`CALLOUT_CHECK_GRANT_ALL=1`, a service granting every session's channel, fails line 2, and
a hub that never drops the killed broker's connection fails line 6.

## clickhouse-identity-rig.sh

Runs check `c-broker-identity`: the event store's reader, Redpanda Connect, reading ClickHouse's two
durables through the identity the NATS auth service admits it by, the CONNECT user `clickhouse`
and an issuer-signed NATS user JWT as its password, on a throwaway three-server cluster that keeps
every client in the global account behind the auth callout (`calloutd`, the broker's decision
code), and writing into `events.bus` on a ClickHouse server. The notification stream comes from
`testnatsstream.Provision` and ClickHouse's durable from the listener's own create
(`bus.Client.EnsureClickHouseDurable`). It checks that the reader reads through each round of
server restarts (`RIG_RESTART_ROUNDS`, `RIG_RESTART_SIGNAL`, `RIG_REFUSE_RECONNECT`), then counts
in the store every message published across the restarts and a credential rotation (a restart of
the reader with a new JWT, as a rotation restarts its Deployment), once the durable's 60 s
acknowledgement wait has passed since the latest of the last id, the last disruption and the last
row stored. Each message is counted by its rows in `events.bus` and in `rig.keyed`, a table keyed
by the owner's id as the typed views keep it: the count passes with none missing, none unread and
each read message one row in the keyed table (`one row per owner's id: N of N`); a second raw row
is reported, and fails it only with `RIG_COUNT_RAW=1`. The background publisher must still be
publishing when it is stopped, which a control shows the check can see. Two controls must fail:
the durable recreated with deliver policy new while messages are published, which leaves some
unread, and a JWT left to expire. It shows that a pull from another identity's durable draws
nothing, runs the negative control Verification writes (calloutd answering ClickHouse with the
other identity's grant, `-clickhouse-grant`), and judges the subjects the reader sent, from the
servers' trace logs, against `natsgrant.ClickHouse`. With `RIG_INBOX_INQUIRY=1` it also runs the
inbox inquiry, no step of the check: Redpanda Connect takes no inbox prefix, so its grant
subscribes `_INBOX.>`.

It needs a ClickHouse server that reads `$RIG_DIR/clickhouse/config.d` (linked into its own
`config.d` once `$RIG_DIR/clickhouse/ready` exists), serves its native port on 127.0.0.1:9000 and
stops at `$RIG_DIR/done`, so it runs as a build Job with ClickHouse beside it; `calloutd`,
`clickhouserig` (`internal/testnats/cmd/`), `nats-server` and `redpanda-connect` come from `RIG_*`
variables. Each line is PASS, FAIL or UNKNOWN, and the last counts them.
`clickhouse-identity-rig.test.sh` holds the store judge and the arguments to recorded files.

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
`backend-count.test.sh` holds it to that behind a stub `go` on `PATH`, which the `test-x86_64`
legs run as `//packages/envoy/scripts:backend_count_test`: a named test with no memory pass fails naming memory,
and a registry directory with no store file (`BACKEND_COUNT_REGISTRY`) is `UNKNOWN`.
`GO_TEST_TIMEOUT` replaces the 5-minute `-timeout` for a run of its own.
The store-form test targets, `cipher_backend_count_test` and `api_backend_count_test`, run `backend-count-check.sh` as their `check` after their tests pass: it converts the target's own `test.log` with the Go SDK's `test2json` (`//bazel/go:test2json`, in the check target's data) and passes the stream to `backend-count.sh --report` ([What the backend count counts](../../../.github/ci-notes/envoy-go-tests.md#what-the-backend-count-counts)).
Where `RUNNER_TEMP` is set, a standalone test run also keeps its report in `$RUNNER_TEMP/go-test-events/backend-count-*.jsonl`, one file per run.
Elsewhere it deletes the temporary report on exit; `--report` writes no events file.

## database-skips.sh

The skip reader of the module's database-backed packages: it reads one package's `go test -json` report and fails on any skip in it but those its `EXPECTED_SKIPS` table names.
A database suite skips, which go test counts as a pass and prints nothing for without `-v`, when its variable is unset, and a `t.Skip` left in one skips it with the variable set.
It runs no `go` command.

```bash
packages/envoy/scripts/database-skips.sh --report REPORT.json [-run=PATTERN] [-skip=PATTERN] --package IMPORT_PATH
```

`--report` names the report, and `--package` names its package by the import path the report gives it (`github.com/sjawhar/envoy/<dir>`); both are required, and events of any other package are not read.
`database-skips-check.sh`, the `check` of the Go targets [What the database skip counter tests](../../../.github/ci-notes/envoy-go-tests.md#what-the-database-skip-counter-tests) names, converts the target's own `test.log` with the Go SDK's `test2json` (`//bazel/go:test2json`, in the check target's data) and reads it so, in the target's sandbox, with no `go` command.
To read a local run, write its report with `go test -json ./internal/dispatch/api/ >REPORT.json` and name the package with `--package`.
`-run=PATTERN` and `-skip=PATTERN` say which tests the run that wrote the report took, as a Bazel target's `-test.run` and `-test.skip` do, each in one shape only, `^(Name|Name|…)$`, each alternative a whole test name: `Test`, `Fuzz` or `Example`, then no whitespace and no regex metacharacter, the rule the test groups list tests by.
Any other shape (`^(.*)$`, `^(A)|(B)$`, a bare name) is refused as a usage error.
An `EXPECTED_SKIPS` line of the package whose test the pattern leaves out is not held, and every other line of the package is, a line whose test the package no longer has among them, which reads UNKNOWN in the report whose pattern takes it.

It prints `SKIP PACKAGE TEST` for each skip that `EXPECTED_SKIPS` does not name, then `database_skips=N`.
The tests `EXPECTED_SKIPS` names skip by their own design in every CI run, which sets the database variables and none of what those tests need (a corpus, a seeded database, a built Lean model, the timing lane's `DISPATCH_BENCH_TIMING`), and are not counted; each line gives its reason, and a line without one is refused.
`api-no-database-skips.sh`, the `check` of the API's no-database target, reads the same table off this script's text.
A report that is missing, empty or no test2json stream, one that holds no test of the package that passed or failed (its tests all skipped, or its `TestMain` returned before it ran them), and an `EXPECTED_SKIPS` line the report must hold and does not, print `database_skips=UNKNOWN`, name what could not be read, and exit 1.
A failed test fails the count.
It exits 0 only when tests ran, none skipped but the expected ones and none failed.
A failure prints, on stderr, each failed test, each test a failed package never finished, that package's output from its first `panic: ` on, that of its tests that did not pass, and any line test2json files under a test after that test's own `--- PASS` or `--- SKIP` (a timed-out binary's goroutine dump and a data race report among them), and the build output.

Its CI callers are in [What the database skip counter tests](../../../.github/ci-notes/envoy-go-tests.md#what-the-database-skip-counter-tests).
`database-skips-report.test.sh`, which a `test-arm64` leg runs as `//packages/envoy/scripts:database_skips_report_test`, holds it to its contract over the recorded test2json reports in `fixtures/database-skips/`, with no `go` command: a passing report passes; a planted unexpected skip fails, naming it; an expected skip passes, and a copy of the script without its line counts it; a report with no test of the package that passed or failed, or an empty, missing or broken one, is UNKNOWN; a failed test fails and is printed, also in a test run twice under one name; `-run=` and `-skip=` narrow which lines a report must hold; and a `go` first on `PATH` is never run.
Each fixture is `go tool test2json -p github.com/sjawhar/envoy/internal/dispatch/api` of a `-v` log, whose lines its `Output` fields hold.
`go-test-checks.test.sh`, which a `test-arm64` leg runs as `//packages/envoy/scripts:go_test_checks_test`, runs `database-skips-check.sh`, `backend-count-check.sh` and `require-one-go-test-pass.sh` as `bazel/go/wrapper.sh` runs a check, from the runfiles of their targets, over the logs in `fixtures/check-logs/`: an expected skip passes and a planted one fails, a test that passed on every store passes and one with a store skipped fails, the one test passed passes and skipped fails; each check exits 2 in runfiles without `test2json`, and none runs a `go` first on `PATH`.
Each log is the output of a planted test binary that ran with `-test.v=test2json`, as `rules_go`'s wrapper runs a Go test under `--config=ci`: the package built with `go test -c`, then the binary run with `-test.v=test2json -test.run <the case's tests>`, its stdout and stderr together, as `wrapper.sh` keeps `inner.log`; each is a `.txt` file, since the repository ignores `*.log`.

## forced-order.sh

Runs the forced-order tests of each package named, every `TestForcedOrder…` test, on a
nats-server whose own code carries hold points: places where a test parks the server's goroutine
(`internal/testnats/hooks.go`, `testnats.Hook`) to force an order its scheduling would only
sometimes produce — a consumer's state write held while a consumer of the same name is deleted
and created again, a JetStream API request held while its server shuts down, released before
`Stop` returns, a committed stream entry held before one server stores it.

```bash
packages/envoy/scripts/forced-order.sh ./internal/testnats/hooktest/
packages/envoy/scripts/forced-order.sh -server 2.10.29 ./internal/testnats/hooktest/
packages/envoy/scripts/forced-order.sh -C packages/daemon ./internal/testnats/
packages/envoy/scripts/forced-order.sh -drop write.preIO ./internal/testnats/hooktest/
packages/envoy/scripts/forced-order.sh -timeout 25m ./internal/bus/
```

It copies nats-server's module at the version it runs out of the module cache, applies
`internal/testnats/testdata/hooked/v<version>/server.patch` to the copy, and adds the shared
`testdata/hooked/zz_measure.go` (the event, the hook and the reporting helpers) and that version's
`zz_measure_write.go` (its consumer state writer, and on 2.15.4 the duplicate-window
hooks, which read that version's own fields). It then runs
`go test -tags odatrace -race -v -run '^TestForcedOrder'` with
nats-server replaced by the copy: for a module of the workspace, in a copy of `go.work` with
absolute `use` paths, so every other module version is the one CI's own build links, except a
module the hooked version requires at a later release (2.10.29 adds `go.uber.org/automaxprocs`);
for a module with no workspace, on a copy of the
module's `go.mod`. A workspace that does not use the module, or that replaces a module with a
directory, is refused.
Replacements whose targets are module versions remain in the copied workspace.
A module whose `go.mod` replaces nats-server is refused because the hooked copy would take
the replacement's place. It reads go's JSON with `jq`. Nothing else of nats-server
changes, the repository's own files are never written, and no other build sees a hook.
The hold points are `write.preIO`, `write.preRename` (2.15.4: 2.10.29 writes `o.dat` in
place), `flush.encoded`, `store.create`, `api.worker`, `client.publish`, `meta.apply`,
`stream.apply`, `vote.request` (2.15.4: a vote request one copy of a Raft group is about to
judge, in the group's own goroutine, named by the group that `meta.apply` gives a consumer; a hold
on each copy but the candidate's keeps a new group from electing its first leader), and
`dedupe.reset` and `dedupe.purged` (2.15.4: a stream update past its
re-arm of the purge of remembered duplicate ids and before it stores the new window, and a purge
that has done its work with the dedupe lock held; 2.10.29's purge takes the lock its update holds
across both steps, so no purge runs between them there), and `system.account` (2.10.29 alone: a
start with its system account made and its Raft send queue started, before it stores the account
the queue's goroutine reads, which reports `sendq.registered` with the account it registered its
client with; a hold at the first until the second starts a member whose Raft messages go nowhere);
`hooks.go` says where each one is. A server's shutdown, and its lame duck, report `server.shutdown`
before they stop anything and `server.down` once the shutdown has waited for its goroutines: the
hook releases every hold on that server at the first and parks none of its goroutines until the
second, so a `Stop` or a `LameDuck` with an operation held returns, and the held operation lands
or fails. 2.15.4's lame duck closes its clients first and leaves JetStream to `Shutdown`, and the
report comes as the lame duck begins, before it moves its Raft leaders.

`-C` names the module, relative to the caller's directory, as `go -C` does (`packages/envoy` by
default), and the packages are relative to it; an empty `-C` is refused. `-server` is the
nats-server version, by default the one the build links; 2.15.4 (the clustered hub's) and
2.10.29 are hooked, and any other version is refused, so a module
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
The refusal harness and the two server targets can run concurrently; none is exclusive.
The linked-server target names no `-server`, so it hooks the version the workspace links and runs `./internal/testnats/hooktest/`, `./internal/bus/`, `./consumernames/`, `./cmd/listener/`, `./internal/dispatch/legion/` and `./internal/topology/`.
The Legion package's three regressions hold `stream.signal` to check that the intake rig's `quiet` and `judgedOrWaiting`, and the window read of `TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute`, wait for an acknowledged message that the durable has not counted.
They run on the linked server alone and need `DISPATCH_TEST_DATABASE_URL`, which the target's own Postgres service gives them (`services = ["postgres"]`).
The topology row runs `TestForcedOrderTheRemakeSendsAgainTheConsumerReadNoMemberAnswers` and `TestForcedOrderTheRemakeConfirmsAnUnansweredDelete` on the linked server alone; both hold `meta.apply`.
It needs no Postgres service.
The linked target's listener row holds `dedupe.reset`.
Every row of `internal/bus` and `consumernames` runs on one copy, an R1 cluster and R3.
The `consumernames` row whose held candidate reads absent holds `vote.request` on each copy of the
candidate's group but the candidate's, so the candidate answers its info with no leader, and it
deletes the candidate only once its votes are released and it is led: no member answers a
delete of a consumer whose group has no leader.
The v2.10.29 target runs hooktest and `./consumernames/` alone: the session consumers and the listener refuse 2.10.29, which also has no `dedupe.reset`, so their rows would all skip there and leave a package whose every forced-order test skipped.
`forced_order_daemon_test` and `forced_order_intake_test`, in the `test-x86_64` legs, run the script with `-C packages/daemon` and no `-server`; the daemon refuses 2.10.29 (`natsversion.Refusal`).
`forced_order_daemon_test` runs `./internal/testnats/`, and `forced_order_intake_test` runs `./internal/intake/`, whose four rows (`durable_names_forced_order_test.go` and `durable_names_reader_close_test.go`) each clone a database and need `LEGION_TEST_PG_DSN`, which the target's own Postgres service gives them.
When `go.mod` moves to a nats-server with no hooks, the unversioned runs, envoy's and the daemon's, fail until the hooks are ported.
Every forced-order target runs go test under a 10-minute timeout (its `GO_TEST_TIMEOUT`, or the script's default) and has a `deadline` of 900 seconds, which bounds the whole target, compilation and listing included.
`.github/ci-notes/forced-order.md` explains the execution inputs, service and budget.

The log shows Go's verbose output. Only `go test -json` stdout goes into the events file.
Where `RUNNER_TEMP` is set, the script keeps the events in `$RUNNER_TEMP/go-test-events/forced-order-*.jsonl`; elsewhere it deletes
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
`store-live-check.test.sh` holds it to its rows behind a stub `go` on `PATH`, which the
`test-x86_64` legs run as `store_live_check_test`: a run whose tests all
passed, with each contract's cases counted and its events kept, also with no events path set;
one of another live test alone; one of the read contract alone; one of the contract with no
case; one with a skip; one with a failed case; one that wrote no event; one with the store's
variables unset; one naming no store; one naming a store with no live tests; and the
`onepassword` row's own: a run of both its contracts, which also reads that the stub `go` was
given `-timeout 30m`, one of its read contract alone, one whose live tests skipped, and one with
its three variables unset.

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
The airlock model's run (`//packages/envoy/internal/cipher/proxyrules:formal_model_airlock` in the `test-arm64` legs of `ci.yaml`, and the `formal-models` job of `ci-results.yaml`) and `k15` of `airlock-check.sh` both run it.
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
no database, model or Lean, and the `test-x86_64` legs run it as `airlock_mutants_apply_test`. It exits 0 when every patch applies, 1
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
ticks, and read the bounds each request is given; CI runs it as `listener_deploy_probe_test` in
the `test-x86_64` legs.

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
CI runs it as `daemon_release_gate_test` in the `test-x86_64` legs, whose harness runs each group
that `--groups` prints over two shards and sets no `DAEMON_RELEASE_GATE_TEST_REAL_NPM`.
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
  read shifts at an unchanged count) and one with no connection but its own make it unknown. The
  event store's reader, Redpanda Connect, is judged by its user, `clickhouse/<user key>`, which the
  auth callout gives no other client (`natscallout`'s `decideClickHouse`): it names no build, as no
  program but Legion's and its plugins' can, and builds no subject, reading only its durables, which
  (b) judges; a census of no connection but its own and the reader's is unknown. It never reads port
  8222.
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
CI runs it as `//packages/envoy/scripts:legacy_subjects_gate_test` in a `test-x86_64` leg of
`.github/workflows/ci.yaml`, where harness.sh runs each group that `--groups` prints, over two
shards.

## Measuring search on a copy of the corpus

Measure search against a copy of the production corpus in a `builds` Job as the evaluation account.
Start the Job with the command in [The copy run](../../../scripts/search-measure/README.md#the-copy-run).
The copy stays in the Job.

`corpus-copy.sh` restores the nightly evaluation export only in that Job as the evaluation account.
For its own tests, it can also restore a local directory that holds a dump of a seeded database.
It prints the restored database's `DATABASE_URL`.

Run `search-smoke.sh` inside the same Job with `--no-snippets`.
For each query in `--queries` (for example, `search-smoke-queries.txt`), it prints totals, a `took_ms` line, and one `pos kind owner id` line per hit.
The flag omits snippets and delete marks, so the Job's output carries no item text.
If the server fails to start, the flag makes the script report the server log's path and line count instead of its contents.
Without the flag, the script prints up to 60 characters of each snippet or the delete mark.

The script starts `envoy-dispatch` from its checkout unless you pass `--binary`.
The server uses a temporary `HOME`, a made-up agent token, a trusted identity header and no NATS.
The server migrates its database at startup. Give it only a disposable database.

In the build's `scripts` list, use an entry like this:

```json
{
  "path": "packages/envoy/scripts/search-smoke.sh",
  "args": ["--queries", "packages/envoy/scripts/search-smoke-queries.txt", "--binary", "{binary}", "--no-snippets"],
  "starts_server": true
}
```

To compare `main` with `head`, add `packages/envoy/scripts/search-latency-compare.sh`
to the `head` build's `scripts` list with `["{main_tree}"]` as its `args`.
The Job runs it as the evaluation account on the same copy and sets `DISPATCH_BENCH_DATABASE_URL`.
It runs `TestSearchLatencyOnCorpus` from each, alternately, for five rounds by default, prints
every run's p50 and p95, and exits 1 when this checkout's median p95 is more than 10% above the
base's. A copy answers in whatever time the machine and its load allow, so the bound is relative,
never a fixed number of milliseconds.

See the [copy-run script entry](../../../scripts/search-measure/README.md#run-spec).

## Measuring the card on a fixed set of questions

`card-questions.sh` measures the command bar's card on a fixed set of questions with the real chat
model: how long each answer takes, its model calls, searches and tokens, and whether a fresh reader
finds it useful. The question set is kept on the Dispatch issue that measures the card, as a TSV
with a header row and the columns `kind`, `project`, `words` and `where`, the last a link to the
item that holds the answer, which the grader never sees; a row with other columns is UNKNOWN. This
repository is public: it holds only the five questions the grading controls quote, which the
investigation of the card published, and no item's text.

```bash
packages/envoy/scripts/card-questions.sh read --questions <card-questions.tsv> --out <corpus> \
  --meaning-query <words> --meaning-project <key> --meaning-hit <href> [--reads 3]
DATABASE_URL=<empty local database> packages/envoy/scripts/card-questions.sh load --corpus <corpus>
DATABASE_URL=<that database> DISPATCH_ANSWERER=endpoint DISPATCH_CHAT_...=... packages/envoy/scripts/card-questions.sh ask \
  --questions <card-questions.tsv> --frozen-hits <corpus>/frozen-search.jsonl [--binary <envoy-dispatch>] \
  [--tries 3] [--bar 5000] [--delay-first-text 6000] [--need-thinking] [--out <dir>]
packages/envoy/scripts/card-questions.sh grade-file --out <dir> <dir>/runs.jsonl
packages/envoy/scripts/card-questions.sh score <dir>/runs.jsonl <grades.tsv>
```

The corpus is a slice of production, not a copy of it: a copy of the whole database runs only
where no model can be called, and production's embedder does not answer a developer's box.

- `read` reads it once through Dispatch's API with the operator's own `dispatch api`, so it holds
  only what that account may read. For each question it keeps production's search answer to the
  words (`keywords_only=false`, limit 20), read `--reads` times with each read's time and
  `took_ms`; every item those hits and the `where` column name, as the card reads each kind (an
  issue with its status, assignee, claim, children and primary document; a document's newest text
  with its blocks; a comment, an ask or a message); and each project. A read that answers degraded
  is read again, up to three tries. One that stays degraded makes the corpus UNKNOWN (exit 2), and
  so does an item the hits or `where` name that could not be read (a hit of a kind the card reads no
  body of is not one), and a failed meaning control: one query whose hit production finds with
  `keywords_only=false` and does not find with `keywords_only=true`. `manifest.json` says which
  projects, how many items of each kind, and when they were read.
- `load` migrates the empty database by starting the server once, writes the slice into it with
  production's keys, ids, block ids and read times, each block's text cut by its byte range of the
  markdown's UTF-8, and then starts the server again and reads each item back through it. It also
  takes the loaded documents out of the server's re-index queues and records each as indexed and
  stated at its version: the server's block and references passes would otherwise cut each
  document again from a tree the slice does not hold, give its unnamed blocks new ids and write
  production's as deleted. Each block's stored text is checked against the database's own rows
  once the server has run, not read back through it: the card reads those rows, no route serves
  them, and the text route renders the document service's tree, which answers an empty document
  here. A status, assignee, claim holder, child's status, document text, block text or body that
  differs from production's read is UNKNOWN.
- `ask` first checks that the frozen answers can seed every question as the server takes them: a
  line with no words or no read, a degraded read, a read with no `took_ms` of zero or more, a
  question named twice, and a question with no answer are UNKNOWN before any server starts. It
  then starts the server with `DISPATCH_TEST_HOOKS=1`, no embedder (`DISPATCH_TEST_EMBEDDER_OFF=1`)
  and `DISPATCH_TEST_GOING_FROZEN_SEARCH` naming the corpus's frozen answers. A run's first search
  with the question's words takes production's answer, held for that read's `took_ms`, and the
  server logs which read it served the run; the n-th such search of a question takes read
  ((n - 1) mod 3) + 1. Every other search of a run, a later one with the same words included, is
  the local keyword search. The server's environment is `PATH`, `TMPDIR` where it is set, the
  harness's own settings and the caller's chat-model settings (`DISPATCH_ANSWERER*`,
  `DISPATCH_CHAT_*`, `DISPATCH_COMMAND_BAR_MODEL_*`), and nothing else of the caller's.
  It asks each question `--tries` times, one run after another, and writes one line per run to
  `runs.jsonl`:
  - the client's time to the first text that stays (a `replace` frame voids the text before it) and
    to the end frame;
  - the answer, its citations, the seed's hits, the read the server served and the `where` item;
  - what the run's record (`dispatch: model aid run`) and steps line (`going: the short answer's
    steps`) logged.

  It prints first text p50 and p90 over every run, a failed run counted as the 30 s window, and
  exits 1 when p90 is above `--bar`, and for nothing else. It also splits each run's first text
  into its two parts: the held seed, which is the seeding search step of its steps line
  (production's search time, which no change to the card's answer moves), and the answer's part,
  which is the rest. It prints both p90s. Where p90 misses `--bar`, it says the held seed puts it
  over when the answer's part has p90 within `--answer-share` (default 3,000 ms: the bar less
  production's 2,000 ms median search once its speed work is live). Otherwise it says the answer's
  part is over its share. `--delay-first-text` holds each stream's read that long: the control that
  shows the harness can see a slow card. A run line with no time, no held seed, no frozen read the
  server logged, or no input and output tokens makes the whole run UNKNOWN, and so does an answered
  run whose input or output tokens are 0, since the run record writes a count its provider never
  reported as 0; so does a line with no thinking tokens under `--need-thinking`, or a set with no
  question. `--server <url>` and `--server-log <file>` use a server already running instead.

Any subcommand that cannot measure is UNKNOWN (exit 2): a server that does not build, start or
answer, a missing tool or `DATABASE_URL`, a corpus that does not load, or any other failure. Exit 1
is a missed bar alone.

Every file goes to `--out`, a `mktemp -d` directory when not given, never the repository, and only
its user may read it.

`grade-file` writes `grading.tsv`, one line per answer: a random id, the words, and the answer as
the bar shows it, which is its text with markdown's escapes rendered, then the items it links.
Nothing else goes in: no kind, build, time, hit or `where`. The lines are shuffled with eleven
controls of the same shape: seven production answers that must grade `nothing`; one reply whose
words only list links to two items and say nothing about what they hold, which must grade
`nothing`, so a grader that counts links as an answer fails it; and three answers that state the
fact asked and link the item that holds it, which must grade `answers`.
`grading-key.tsv` beside it joins the ids back and is never shown to the grader. `score`
reads a grades file of `id<TAB>grade` lines and prints the useful rate overall and by kind; it is
UNKNOWN (exit 2) when a control has the wrong grade or an answer has none, and a new reader grades
again. `card-questions.test.sh` checks the bar, each UNKNOWN, the reads, the loader's SQL and the
controls over stand-ins, its run record and steps line as a real server logged them
(`fixtures/card-questions/server-log.txt`); CI runs it as `//packages/envoy/scripts:card_questions_test`.

### The grading rule

The grader is a fresh reader: a model given only `grading.tsv` and this rule, with no repository,
Dispatch, plan or code, of another model family than the one that answered. For each line it
writes one grade, and the grade follows what the reply's words say, not the links it carries:

- `answers`: the words state the fact the question asks for (a count, a status, a name, what a
  thing is, a pull request), with a link to an item.
- `points`: the words do not state that fact but say where the answer is and why, such as
  "INFRA-1588's plan, task s3, holds the bar".
- `nothing`: any other reply, whatever links it carries, such as a reply that says Dispatch holds
  no answer or that the question needs another surface, a reply of links whose words say nothing
  about what they hold, a reply to another question, or no reply.

A reply is useful when it grades `answers` or `points`. The reader does not judge whether a fact
is true: the server's check holds each number to an item or a read, and the set's `where` column
lets a later reader check a fact.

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
packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> [--web-only] --out <dir> [--receipt <file>]
packages/envoy/scripts/build-dispatch-build.sh --commit <sha> --archive <tar> [--node-modules <tar>] [--web-only] --out <dir> [--receipt <file>]
packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --repo <git-dir> --web-only --out <dir> [--receipt <file>]
packages/envoy/scripts/build-dispatch-build.sh (--commit <sha|tag> | --previous-release) --resolve
```

`--previous-release` builds the newest `legion-envoy-v*` tag that is an ancestor of the merge base
of `HEAD` and `origin/main`. `DISPATCH_RELEASE_BASE`, when set, names another commit or ref in place
of `origin/main`; `dispatch-build-prepare.sh` sets it to CI's pinned change base or to its own
private main ref. `--commit HEAD` builds the current branch the same way.
Without `--repo` or `--archive`, the script refuses a commit that is not an ancestor of `HEAD`.
A full build also refuses a commit older than the release `legion-envoy-v30.11.0`, the oldest build either test
can run as the earlier side: that release carries migration 0117, from which two builds share one
database, and migration 20261111210103, after which every project it creates must name a default
assignee (`internal/dispatch/store/README.md`), serves on a socket handed to it, which
the browser harness holds for it, and knows the one dev sign-in cookie key that run gives both of
its servers.
`<dir>` must be absent or empty, or already hold a complete build of the same commit in the requested mode, which the script leaves as it is.
A full build holds `envoy-dispatch`, `web/` (the web app), `dispatch.js` (the `dispatch` command, run as
`bun dispatch.js`), `pmdoc/testdata/corpus/`, `pmdoc/schema/blocks.json` and `text/testdata/` from
the commit, and `COMMIT`, the full sha, written last.
Point `DISPATCH_PREVIOUS_BUILD` at `<dir>` to run the two-build test.

`--web-only` builds only `web/` and `COMMIT`, without `go`, the server binary, the CLI bundle, or the server floor-release check.
`COMMIT` marks completion only for the requested mode: web-only can reuse a full build's web output, but a full request refuses web-only output as nonempty and incomplete.

`--repo <git-dir>` needs `--web-only`: it reads `--commit` from that repository instead of this
checkout, and makes neither check that reads this checkout's history (an ancestor of `HEAD`, the
floor release), for a caller that pins the commit and fetches it alone into a scratch repository
first (`packages/dispatch/web_build.bzl`). A full build from `--repo` would skip the floor-release
check, so the script refuses it as a usage error. `--archive <tar>` reads the commit's tree from
that tar (`git archive`'s output) instead of a repository, for a build with no git at all:
`--commit` then gives the sha `COMMIT` records, and the history checks are skipped as with `--repo`.
`dispatch_release_source` (`defs.bzl`) makes the tar for a full build, and makes those checks
itself before it fetches anything more: the pin must be a commit of main, and `FLOOR_COMMIT` of
`dispatch-build-pins.txt`, the commit of `legion-envoy-v30.11.0`, must be its ancestor or the pin
itself. `--node-modules <tar>`
extracts that tar of the commit's install, every `node_modules` directory at its path from the root,
into the archive in place of `bun install`, so the build reads no package registry
(`dispatch_release_source` makes this tar too). `go build` takes `GOTOOLCHAIN` from the caller,
`auto` where it sets none. `--repo`, `--archive`, `--node-modules` or `--web-only` with `--resolve` is
a usage error.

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
sha the script would build, which `dispatch-build-prepare.sh resolve` prints for the steps with id
`builds` of `.github/workflows/ci.yaml` and of `.github/workflows/ci-caches.yaml`'s `dispatch-builds`
fill, which key each cache entry of the build by it.

```bash
packages/envoy/scripts/build-dispatch-build.sh --previous-release --resolve
```

## dispatch-build-prepare.sh and the two-build scenarios

A two-build target reads each earlier Dispatch build either as a Bazel output it holds or as a
build it prepares itself from git history, in a directory of its own, so no test has to run before
another and none shares a directory with another. The prepared builds come from
`dispatch-build-prepare.sh`:

```bash
packages/envoy/scripts/dispatch-build-prepare.sh resolve <build>
packages/envoy/scripts/dispatch-build-prepare.sh prepare <build> <dir>
packages/envoy/scripts/dispatch-build-prepare.sh builder <build>
```

`<build>` is `previous` (the commit `TWO_BUILDS_PREVIOUS` names, else the newest `legion-envoy-v*`
release in main's history) or `first-rollout` (the commit `dispatch-build-pins.txt` pins; the
first-rollout tag must still name it). The base release, the keyed-write rollback build, the
rank-first build and this tree's own build are Bazel outputs a cacheable target holds, so nothing
prepares them. `resolve` prints the full sha with `build-dispatch-build.sh --resolve`'s refusals.
`prepare` writes the build into an absent or empty `<dir>`: where `DISPATCH_BUILD_CACHE` names
restored cache entries (a colon-separated list), it copies the entry whose `COMMIT` is the resolved
commit and lets `build-dispatch-build.sh` check the copy, building instead where the copy is
incomplete; with no such entry it builds. `builder` is the step of
`//packages/envoy/scripts:dispatch_previous_build` and `:dispatch_first_rollout_build`. All three
run from the checkout, never a runfiles copy. A CI leg fetches the history before its tests
(`.github/scripts/fetch-main-history.sh`) and pins `origin/main` to `LEGION_BASE_SHA`.
Each command locks the repository's common directory and reads one snapshot of origin's release-tag
refs with `git ls-remote --refs`. With `LEGION_BASE_SHA` set, it uses that commit as the release
base and never fetches main. Otherwise it also reads origin's main and fetches it, if needed, into
`refs/dispatch-build/main`, then freezes its commit as the release base under the lock. It never
writes `origin/main` (`--refmap=` prevents Git from updating that tracking ref as a side effect).
It fetches changed refs and missing history, without files in a partial or shallow checkout (a shallow checkout that is not partial becomes a partial clone of origin), then compares again. It refuses a remote it cannot
read, an incomplete fetch, or a local-only release tag: it never deletes a local tag or selects a
release that origin does not advertise.

The lock `dispatch-build-history.lock` is in the repository's common directory (`git rev-parse
--git-common-dir`), shared by its worktrees. Each remote read and fetch is tried up to three times,
with a 300-second bound per attempt. The fetch prints its exact arguments; common Git failures are
reported by class (such as a DNS failure or a ref that origin did not provide) without printing
Git's potentially credential-bearing diagnostic. A whole checkout whose refs match the snapshot
fetches no objects, but still needs the remote ref read. A shallow checkout is made whole even
when all its refs are present: `build-dispatch-build.sh` refuses a shallow checkout.

`dispatch-build-pins.txt` holds the previous-release, first-rollout, base, keyed-write rollback and
rank-first commits, and the floor release's (`FLOOR_COMMIT`), which every fetched pin must descend
from. `dispatch-build-prepare.sh`, the steps with id `builds` of `.github/workflows/ci.yaml` and of
`.github/workflows/ci-caches.yaml`'s `dispatch-builds` fill (through `dispatch-build-prepare.sh
resolve`) read the file itself, so the fill keys each entry by the commit the targets look for.
`@dispatch_build_pins` (`bazel/dispatch_pins.bzl`) reads it for this package's BUILD file.

The held builds are Bazel outputs. Each pinned commit is fetched first: `dispatch_release_source`
(`defs.bzl`) is a tar of that commit's tree (`git archive`), a tar of its install (`bun install
--frozen-lockfile --ignore-scripts`, every `node_modules` directory) and its Go modules as a
`GOPROXY=file://` tree, each zip pinned by the commit's sums; it is the one action of a release
that reads the network. `dispatch_release_build` then runs `build-dispatch-build.sh --commit <pin>
--archive <fetched tar> --node-modules <fetched tar>` with `GOPROXY=file://<fetched modules>`, with
no network, so the remote cache keeps both and a run fetches or builds only when the pin, the
script or the tools change. The fetch is an action, not a repository rule, for the reason
`go_module_proxy` is one: a repository is fetched again in every output base that analyzes a target
holding it (measured: 2.7 GB and 247 s for one release), while an action's output is served from
the cache. `//packages/envoy/scripts:dispatch_previous_release`, `:dispatch_first_rollout_release`,
`:dispatch_retry_rollback_release`, `:dispatch_rank_first_release` and `:dispatch_base_release` are
the releases.
`dispatch_tree_build` lays out this tree's own build the same way, from Bazel outputs of this tree:
`//packages/envoy/cmd/dispatch:dispatch_current_build`. `dispatch_next_release_build` builds release
N+1, this tree with shipped migrations edited, offline in one action from `dispatch_go_sources`, the
edits written by `//packages/envoy/cmd/dispatch/nextrelease`.
`.github/workflows/release-envoy-listener.yaml` moves `PREVIOUS_RELEASE_COMMIT` to each release it
tags, on the branch `release-pin` (`release-push.sh push-pin`, with the deploy key, in the step that
pushes the tag); INFRA's controller opens or updates the one pull request from that branch.

`dispatch_build_test` (`defs.bzl`) makes one scenario a test of its own: an `sh_test` that runs
`dispatch-build-test.sh`, which names each held build by its runfiles path and prepares each other
build into `$TEST_TMPDIR`, then runs the scenario's inner test binary (the package's `go_test`
compiled with the scenario's build tag) through `bazel/go/wrapper.sh`: over the tag's tests, or over
one named test, which `require-one-go-test-pass.sh` (the target `:require_one_go_test_pass`, which
holds the Go SDK's `test2json`, `//bazel/go:test2json`) then requires to have passed alone, from the
test2json events it writes to `$TEST_UNDECLARED_OUTPUTS_DIR/go-test-events.jsonl`. With `services`,
the target starts its own servers first (`bazel/go/services.bzl`).

`//packages/envoy/cmd/dispatch` holds four. `dispatch_twobuild_previous_test` pairs this tree with
the pinned previous release and includes the protocol-0 refusal rows against the pinned
first-rollout build. It, `dispatch_twobuild_same_test` (this tree beside its own build) and
`dispatch_basebuild_test` (`TestNoReadReachesTheDecisionsDocument` beside the pinned base release,
which `--base-build` links as `$TMPDIR/base-dispatch`) hold every build, run in the sandbox with
a Postgres server of their own, and are cacheable.
`dispatch_twobuild_newest_release_test` pairs this tree with the newest release in its history (or
the one a release dispatch names) and runs in the schedule and the release route. The two builders
(`dispatch_previous_build`, `dispatch_first_rollout_build`) prepare a build no merge-group target
reads, so they run there too.

A target that prepares a build reads the checkout: the runner resolves the declared `.bazelversion`
runfile to the checkout and verifies that it is the git root, so such a target runs outside the
sandbox and is external. A copied runfile without a checkout is an error, not a substitute for that
history.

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
fake Dispatch, with the real curl, in about a second; the `test-x86_64` legs run it as
`dispatch_export_test`, and `cd packages/envoy && bash scripts/dispatch-export.test.sh` runs it locally.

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
they compare `main`'s statements at 497581c7 (`search_oracle_test.go`) with the head's. The head's
side is statements built from the keyword and meaning bodies that a search at a past time and the
related-item check share, over the items' own tables' keyword arms ranked by `ts_rank_cd`; no
route runs those exact statements, and a search of the present ranks its keyword half by BM25 in a
read of its own, which this split does not measure. Each run is split into the keyword arms'
ranking, the keyword arms' reads of their matches, each meaning arm, the page and `CTE q`.
The ranking is the keyword arms' reads less those of the same statement with a constant rank in
place of `ts_rank_cd`. Unlike the measurements above, this one also runs against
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
streams it. It builds `./cmd/dispatch`, starts the fake Anthropic Messages model it serves itself,
boots the binary against `DATABASE_URL` with the command bar's model group
(`DISPATCH_COMMAND_BAR_MODEL_*`) pointed at that model, reads `GET /api/v1/going/capability` and
refuses anything but `{"model_configured":true,"answer":{"configured":true,"model":"going-smoke-fake"}}`,
seeds a project and an issue whose own text is worth citing through the API as the identity
header's person, asks a question of that issue over `POST /api/v1/going/requests` and prints the
run's id and `ends_at`, then prints every frame of `GET /api/v1/going/requests/{id}/stream` as
`<elapsed ms> <event> <data>` as it arrives, so two builds' runs diff, with the first `text`
frame's arrival on a line of its own. It ends `going-smoke: OK` only when the stream carried at
least one `text` frame, exactly one `item` frame naming the seeded issue and exactly one terminal
frame, and the first `text` frame arrived before the stream ended; any refusal names what was
missing and prints the server's and the model's logs. It needs `curl`, `jq`, `python3` and `psql`,
and names the one it cannot find.

No cloud model is called: the model is a fake the script starts. It serves plain HTTP on
`127.0.0.1`, which the group's endpoint takes for a loopback host. The fake answers a streamed
message that links the seeded issue by the href the server gave it, in several deltas with a
pause between them, and refuses any call that does not present the key
`DISPATCH_COMMAND_BAR_MODEL_KEY_FILE` holds, or that asks for reasoning, so a run that reports OK
is one whose key file reached the call and whose card asked for none. The server runs with a
throwaway `HOME`, a made-up agent token and a trusted identity header, so it reads no operator
configuration and holds no credential, and with NATS off. `DATABASE_URL` names the Postgres server
rather than one database: the run makes a database of its own on it, which the binary migrates as
every start does, and drops it at the end.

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
- `--no-model` — boot the server with no `DISPATCH_COMMAND_BAR_MODEL_*` setting. That is the
  other negative control: the capability route answers that no model is configured and the run
  exits 1 naming it.

No CI job runs this one, and none should: it builds the binary, boots a server and reads an answer
as it streams, which takes a machine with a Postgres server and the better part of a minute, and
what it proves is that a reader gets an answer on a real deployment's own path — a thing a person
reads rather than a status a job reports. Run it by hand, or as the role proving a change to
`going/`, to the command bar's model group in `cmd/dispatch`, or to the three `going` routes, and
paste its output: the frame lines are the evidence.
