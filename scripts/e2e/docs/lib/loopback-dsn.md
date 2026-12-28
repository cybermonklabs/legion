# lib/loopback-dsn.py

Prints what libpq reads from a PostgreSQL DSN, rewrites that DSN to name a run's own database, as a connection string or a `postgres://` URL, or refuses the DSN in one line.
Python 3.9 or later, the standard library, and libpq itself, which it loads with `ctypes`.
Every proof that creates, resets or drops something on the server its caller's DSN names reads that DSN with it before it starts anything, through [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s helpers.
The call sites are grouped by how they pass the DSN:

- With the DSN itself, through `require_loopback_dsn` or `run_database_url`:
  [`plan-pointer-drive.sh`](../plan-pointer-drive.md#plan-pointer-drivesh), [`verification-results.sh`](../verification-results.md#verification-resultssh), [`typed-block-parity.sh`](../typed-block-parity.md#typed-block-paritysh), [`dispatch-claimant-delivery.sh`](../dispatch-claimant-delivery.md#dispatch-claimant-deliverysh), [`answers-cursor.sh`](../answers-cursor.md#answers-cursorsh), [`clean-session-stop-tmux.sh`](../clean-session-stop-tmux.md#clean-session-stop-tmuxsh), [`envoy-session-states.sh`](../envoy-session-states.md#envoy-session-statessh), [`dispatch-broker.sh`](../dispatch-broker.md#dispatch-brokersh), [`dispatch-served-addresses.sh`](../dispatch-served-addresses.md#dispatch-served-addressessh), [`check-states-publish.sh`](../check-states-publish.md#check-states-publishsh), [`architecture-kinds.sh`](../architecture-kinds.md#architecture-kindssh), and [`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh).
  `lib/two-builds.sh` reads `DATABASE_URL` once for `dispatch-two-builds.sh`, `dispatch-search-two-builds.sh` and `dispatch-historical-search-two-builds.sh`.

- With the variable's name, through `require_loopback_env`:
  [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh)'s `prerequisites` check reads `LEGION_TEST_PG_DSN` for every entry script that sources it.
  Through the copy that file sources, the negative controls of [`busy-relaunch-delivery.sh`](../busy-relaunch-delivery.md#busy-relaunch-deliverysh), [`left-session-claims.sh`](../left-session-claims.md#left-session-claimssh) and [`production-check-look-id.sh`](../production-check-look-id.md#production-check-look-idsh) check the DSN before each takes the base commit's tree.
  The `arguments` check of [`approved-version-news.sh`](../approved-version-news.md#approved-version-newssh) uses that copy before it builds or extracts anything.
  [`hook-prompt-two-builds.sh`](../hook-prompt-two-builds.md#hook-prompt-two-buildssh)'s `prerequisites` check reads the DSN before it takes the base commit's tree, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
  [`lib/hnsw-freeze.sh`](./hnsw-freeze.md) reads `DATABASE_URL` for [`hnsw-freeze-scenarios.sh`](../hnsw-freeze-scenarios.md) and [`hnsw-freeze-seed.sh`](../hnsw-freeze-seed.md) before creating directories or building anything.
  [`leading-mark-reads.sh`](../leading-mark-reads.md#leading-mark-readssh)'s setup step reads the DSN before it builds anything, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself, and each of its parts then names its own database through `run_database_url_env`.
  [`composed-workflows.sh`](../composed-workflows.md#composed-workflowssh) reads `LEGION_TEST_PG_DSN` before it builds anything, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
  [`write-counts.sh`](../write-counts.md#write-countssh) reads `DATABASE_URL` before it makes a directory or builds anything, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
  [`dispatch-compose-credential.sh`](../dispatch-compose-credential.md#dispatch-compose-credentialsh) reads `LEGION_TEST_PG_DSN`, or `DATABASE_URL`, before it starts `dev-stack.sh` or builds anything, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself, then creates and drops its compose Dispatch's database with `psql_env`.

- With the variable's name, through `run_database_url_env` alone, in the step that names the run's own database:
  [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh), [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) and [`dispatch-live-stop.sh`](../dispatch-live-stop.md#dispatch-live-stopsh).
  [`stage1-skeleton.sh`](../stage1-skeleton.md#stage1-skeletonsh) does the same, then calls `host_and_keywords` and `connection_string` to give the daemon its wrong-password and proxied connections to that database.
  `envoy-session-delivery.sh --pi-sql-session` also names a second database there, Oh My Pi's sessions database, through `run_database_postgres_url_env`, the same read in its URL form.

- The skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`, uses both forms through the copy [`lib/rig.sh`](./rig.md#librigsh) sources.
  Its `services_up` reads a batch's `SKILL_SCENARIOS_POSTGRES_URL` with `require_loopback_env`.
  It checks there with `run_database_url_env` that a run's connection string can carry the URL.
  Its `own_dispatch` gives each run's Dispatch the string `run_database_url` rebuilds.

- Through a proof-local wrapper of the Python CLI:
  [`dispatch-delivery-intents.sh`](../dispatch-delivery-intents.md) calls `loopback-dsn.py --dbname` before it starts its stack.
  Its [`SQL helper`](delivery-intents-db.md) imports `host_and_keywords` before each create, drop or driver query.

A caller that holds the DSN in a variable calls the guard in one line:

```sh
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
```

A shared harness checks the DSN for every proof, even if the entry script already checked it.
[`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh) checks `LEGION_TEST_PG_DSN` with `require_loopback_env` in `prerequisites`.
[`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh) checks `DATABASE_URL` once for each two-builds proof.
An entry script must check the DSN before any build, extraction or installation that precedes the shared harness's run.
[`approved-version-news.sh`](../approved-version-news.md#approved-version-newssh)'s `arguments` check and [`busy-relaunch-delivery.sh`](../busy-relaunch-delivery.md#busy-relaunch-deliverysh)'s negative control do this.
Both use the same guard, so an invalid DSN fails before that work starts.
Find callers by searching for the four guard function names above.
`require_loopback_env` takes the variable's name rather than its value and hands the value to `require_loopback_dsn` with the shell's xtrace off, so a run under `bash -x` traces no DSN, where a caller's own line that passed the DSN would trace it.
`run_database_url_env` takes the variable's name in the same way.
[`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh), [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) and [`dispatch-live-stop.sh`](../dispatch-live-stop.md#dispatch-live-stopsh) create and drop their database with `psql_env`, which takes the name in the same way too, and `envoy-session-delivery.sh --pi-sql-session` creates and drops its second database, Oh My Pi's sessions database, the same way.
Stage 1 also uses `psql_env` to create and drop its database.
`envoy-session-delivery.sh` and `dispatch-session-settings.sh` pass the rebuilt connection string to Dispatch from a subshell, and `envoy-session-delivery.sh --pi-sql-session` writes the `postgres://` URL `run_database_postgres_url_env` gives for its second database into Oh My Pi's DSN file from one.
They turn xtrace off before that subshell expands the string or the URL, so `bash -x` traces no part of the DSN.
This guard is the first of two frames for the whole-daemon proofs: it reads the caller's DSN with libpq in the shell, and the test binary each of them runs reads every DSN it builds from that one back with pgx inside itself (`DatabaseURL`, `packages/daemon/internal/testpg/testdb/testdb.go`).
The rationale is written once, above `require_loopback_dsn` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh): the client the run then writes that server with must be libpq too, because libpq and a URL parser read different text as the host.
That comment describes the clients and the libpq/pgx compatibility requirement for the raw-DSN proofs and the binary's rewrites.
It names the URI and loopback cases to exercise when the pgx pin changes.
`packages/envoy/go.mod` and `packages/daemon/go.mod` define the pinned pgx version.

A caller clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` before its first connection, because this helper reads the DSN alone.
psql reads `PGHOSTADDR`, and `PGSERVICE` with `PGSERVICEFILE` name an entry of `~/.pg_service.conf` that can set `hostaddr`.
Measured with an exported entry that sets `hostaddr=127.0.0.2`: psql connected to 127.0.0.2, and the helper printed `127.0.0.1` for the same DSN.
Each call site drops the three before its first connection: in the sweep of the environment it does not inherit, or in an `unset` of its own.
[`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh) does it for the two two-builds proofs, and [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh) in `prerequisites`, before its own call.
[`lib/hnsw-freeze.sh`](./hnsw-freeze.md) also clears all three before its guard call.
An entry script that checks the DSN before a shared harness must also unset them before that check.
[`composed-workflows.sh`](../composed-workflows.md#composed-workflowssh) does this, and [`write-counts.sh`](../write-counts.md#write-countssh) and [`dispatch-compose-credential.sh`](../dispatch-compose-credential.md#dispatch-compose-credentialsh) unset all three before their own calls.

`loopback-dsn.py NAME WHAT` reads the DSN from the environment variable NAME, never from the command line, so no process list holds its password.
WHAT is what the run does on that server, in a few words, and a refusal about the host ends with it.
The helper prints the host and exits 0 when libpq reads one loopback host from the DSN: `127.0.0.1`, `localhost` or `::1`.
Every other answer is a refusal: one line on stderr and exit 1.
The host is the one libpq reads, wherever the DSN puts it: `postgres://localhost:5433/db?host=127.0.0.1` is accepted and its host is `127.0.0.1`, and `postgres://evil.example?x=@localhost` is accepted and its host is `localhost`, since libpq reads `evil.example?x=` there as the user name.

libpq's own parser reads the DSN (`PQconninfoParse`), because a shell pattern and libpq disagree about which text is the host.
libpq ends the user name at the first `@`, and a `?` does not end it, so the host of `postgres://localhost?sslmode=disable@evil.example/db` is `evil.example`, while a pattern that ends the authority at the first `?` reads `localhost`.
libpq decodes a percent sign in a parameter key too, so `%68ost=` reaches it as `host=`, and it reads the whole DSN, while a reader that takes the parameters one line at a time reads the first line alone.
A WHATWG `URL` ends the user name at the last `@` and starts the query at the first `?`, so it reads the host of `postgres://u@localhost:5432@10.1.2.3/db` as 10.1.2.3 and the host of `postgres://evil.example?@localhost/db` as evil.example, where libpq reads `localhost` in both and the helper prints it.
Measured with psql 18.6: the first names the port `5432@10.1.2.3`, which psql refuses before it connects anywhere, and the second connects to `localhost (127.0.0.1)`.

`loopback-dsn.py NAME WHAT --dbname DATABASE` prints the connection string that gives a run its own database on the host the DSN names.
The proofs reach it through `run_database_url` or `run_database_url_env` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh), except for `dispatch-delivery-intents.sh`, whose proof-local wrapper discards DSN-derived refusal text.
The string is the keywords libpq reads from the DSN, with DATABASE as `dbname`, written as `dbname='…' host='…'`: the keyword/value form libpq and pgx read wherever they read a URL.
It is rebuilt and not appended to.
A `?dbname=` or `&dbname=` appended to the DSN's own text takes its separator from a `?` that can be inside the user name, where it starts no query, and it breaks a DSN whose text ends in a `?`.
A join of the DSN's server, the database and the DSN's parameters is worse: a `?dbname=other` the caller's DSN carries outranks the path for libpq and for pgx, so the run migrates `other`.
libpq reads the rebuilt string back before the helper prints it: libpq must read DATABASE as the database, the same host as the DSN names, and every other keyword as the DSN sets it.
Every value reaches that string as libpq decoded it, so this mode also refuses a value that holds a character that does not print: a newline in a password is a line break in a string the caller writes into a file, and a byte that is no UTF-8 text is a surrogate (`U+DCFF` for the byte `0xFF`) that no file carries back to psql.
A refusal names the database, the host, and every keyword libpq does not read back as the DSN sets it.

`loopback-dsn.py NAME WHAT --url DATABASE` prints the same connection as a `postgres://` URL, for a client that takes no keyword/value string: Bun's SQL client, to which Oh My Pi hands the contents of its `OMP_SESSION_SQL_DSN_FILE`.
`envoy-session-delivery.sh --pi-sql-session` reaches it through `run_database_postgres_url_env`.
It refuses what `--dbname` refuses, and two more: a keyword such a URL does not carry (it carries `host`, `port`, `user`, `password`, `dbname` and `sslmode`), and a port that is no number.
Every other value is percent-encoded.
A password with no user name goes after an empty user name and its colon, before the `@`, which libpq and Bun's SQL client both read as no user name, as the DSN gives it.
libpq reads the URL back before the helper prints it, as it reads back the `--dbname` string.

The refusals are a character that does not print in the DSN (`str.isprintable()` is false for the C0 controls, DEL, the C1 controls, the bidirectional format characters and the surrogates), a host, `hostaddr` or `service` holding a character that does not print after libpq decodes it, a DSN libpq cannot parse, a DSN with no host, a host list of more than one (libpq connects to the next host when the first does not answer), a `hostaddr` parameter, a `service` parameter (whose entry in `~/.pg_service.conf` can set `hostaddr`, which sends the connection to another address), and a host that is none of the three loopback names.
The `service` refusal applies to the keyword's presence, including `service=''` and URL parameters whose decoded name is `service`.
The `--dbname` mode refuses one more: any keyword whose value holds such a character, since it writes every value back.
Each refusal names what libpq read — the host, the hostaddr or the service, or else the keyword alone — and prints no other part of the DSN, because the user name and the password are in it.
It prints a value only where every character of the value prints, so a refusal is one line and writes no escape sequence to the terminal.
Each value is decoded with `errors="surrogateescape"`, which round-trips every byte, so host mode takes the DSNs libpq takes, whatever bytes a password holds: it writes no value back.
Where `ctypes.util.find_library("pq")` finds no libpq, every DSN is refused and the refusal names libpq.
There is no second, weaker check to fall back on.

`LOOPBACK_LIBPQ`, when present, selects the exact absolute library file for both parsing and any importing SQL client.
The file must exist and load as libpq.
An explicitly empty, relative, missing or unloadable path refuses without discovery or fallback.
When the input is absent, `ctypes.util.find_library("pq")` keeps its normal discovery behavior.
[`dispatch-delivery-intents.sh`](../dispatch-delivery-intents.md) sets this input to its declared library under Bazel and keeps that library's directory in `LD_LIBRARY_PATH` for its dependencies.

# lib/loopback-dsn.sh

The two helpers a proof that writes a PostgreSQL server reads its caller's DSN with, and the one copy of why they ask libpq.
Both answers come from [`lib/loopback-dsn.py`](#libloopback-dsnpy), which this file addresses beside itself, so it needs nothing of its caller's.
A third helper, `empty_public_schema`, empties the database a run was given, so that a server migrates it from nothing, and a fourth, `psql_env`, runs `psql` on the DSN a variable holds.
Each call site that [`lib/loopback-dsn.py`](#libloopback-dsnpy) lists has this file in one of three ways:

- Through [`lib/rig.sh`](./rig.md#librigsh), which sources it: `plan-pointer-drive.sh`, `verification-results.sh`, `typed-block-parity.sh`, `dispatch-claimant-delivery.sh`, `answers-cursor.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh`, `dispatch-session-settings.sh`, `dispatch-live-stop.sh`, `check-states-publish.sh`, [`architecture-kinds.sh`](../architecture-kinds.md#architecture-kindssh), [`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh) and pi-legion's skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`.

- On its own: [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh), `dispatch-broker.sh`, `dispatch-served-addresses.sh`, `hook-prompt-two-builds.sh`, [`leading-mark-reads.sh`](../leading-mark-reads.md#leading-mark-readssh), [`composed-workflows.sh`](../composed-workflows.md#composed-workflowssh), [`write-counts.sh`](../write-counts.md#write-countssh), [`dispatch-compose-credential.sh`](../dispatch-compose-credential.md#dispatch-compose-credentialsh), [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh) and [`lib/hnsw-freeze.sh`](./hnsw-freeze.md).
  `envoy-session-delivery.sh` keeps an `await_port_file` and a `keep_port` of its own and sources no rig.
  `lib/live-daemon-proof.sh` calls `require_loopback_env` in `prerequisites` for each proof that makes its run.
  `lib/hnsw-freeze.sh` calls `require_loopback_env` before directory creation or builds for both freeze proof entry scripts.

- Through [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh): `busy-relaunch-delivery.sh`, `left-session-claims.sh` and `production-check-look-id.sh`, which call `require_loopback_env` once more for their negative controls.
  `approved-version-news.sh` also uses that copy in its own `arguments` check, before it builds or extracts anything.

```sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"     # sourced, never run
```

- `require_loopback_dsn VAR NAME DSN WHAT`

  assigns VAR the host libpq reads from DSN, which is `127.0.0.1`, `localhost` or `::1`, and returns 0.
  For a DSN [`lib/loopback-dsn.py`](#libloopback-dsnpy) refuses it assigns VAR that refusal line and returns 1, so each caller ends the run in its own words (`|| fail "$db_host"`, and `|| refuse "$db_host"` in [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh), whose `refuse` exits 2).
  NAME is the environment variable the caller read DSN from, and it starts the refusal, and WHAT is what the run does on that server, in a few words.
  The comment above it is the one copy of why every proof asks libpq, which clients the proofs then write the server with, and what a raise of the pinned pgx moves

- `require_loopback_env VAR NAME WHAT`

  is `require_loopback_dsn` on the DSN the variable NAME holds, read inside the function rather than passed by its caller.
  A caller's own `require_loopback_dsn VAR NAME "$NAME" WHAT` line carries the DSN, which a run under `bash -x` writes into its transcript, while this call carries the variable's name alone.

- `run_database_url VAR NAME DSN DATABASE WHAT`

  assigns VAR the connection string that names the run's own database DATABASE on the server DSN names, so nothing the run starts writes the database the caller's DSN itself names, and returns 0.
  For a DSN the helper refuses it assigns VAR that refusal line and returns 1, the contract `require_loopback_dsn` has, so the caller chooses how the run ends.
  [`lib/loopback-dsn.py`](#libloopback-dsnpy) rebuilds that string from the keywords libpq reads and reads it back before it prints it, and NAME, the variable the caller read DSN from, starts the refusal a DSN it will not take earns.
  WHAT is what the run does on that server, in a few words.
  This mode refuses every DSN the guard refuses, and a value the rebuilt string cannot carry as well.
  [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh), [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) and [`dispatch-live-stop.sh`](../dispatch-live-stop.md#dispatch-live-stopsh) call it through `run_database_url_env` in their setup step as their one read of the DSN, before any build or service starts.

- `run_database_url_env VAR NAME DATABASE WHAT`

  is `run_database_url` on the DSN the variable NAME holds, read inside the function rather than passed by its caller, as `require_loopback_env` reads it.
  [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh), [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) and [`dispatch-live-stop.sh`](../dispatch-live-stop.md#dispatch-live-stopsh) call it.
  [`leading-mark-reads.sh`](../leading-mark-reads.md#leading-mark-readssh) calls it once for each of its parts, each of which runs on a database of its own.
  The skill-scenario rig's `services_up` also calls it, for the placeholder database it checks a batch's URL against.

- `run_database_postgres_url_env VAR NAME DATABASE WHAT`

  is `run_database_url_env`, but assigns VAR the connection as a `postgres://` URL, the `--url` mode of [`lib/loopback-dsn.py`](#libloopback-dsnpy), for a client that takes no keyword/value string: Bun's SQL client, which Oh My Pi opens its SQL session storage with.
  It refuses what `run_database_url_env` refuses, and a DSN the URL cannot carry.
  [`envoy-session-delivery.sh --pi-sql-session`](../envoy-session-delivery.md#envoy-session-deliverysh) calls it in its setup step for its second database, Oh My Pi's sessions database, and writes the URL into Oh My Pi's DSN file.

- `psql_env NAME ARG…`

  runs `psql` on the DSN the variable NAME holds, with ARG… after it, and returns `psql`'s status; the DSN is read inside the function rather than passed by its caller, as `require_loopback_env` reads it.
  [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh), [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) and [`dispatch-live-stop.sh`](../dispatch-live-stop.md#dispatch-live-stopsh) create and drop their run's database through it, and `envoy-session-delivery.sh --pi-sql-session` creates, reads and drops its second database through it too.
  [`leading-mark-reads.sh`](../leading-mark-reads.md#leading-mark-readssh) creates and drops each part's database through it.
  [`dispatch-record-events/run.sh`](../dispatch-record-events.md#dispatch-record-eventsrunsh) creates and drops its run's database through it.

- `empty_public_schema URL`

  drops every table, view, sequence, routine and type of the `public` schema of the database URL names, and keeps the extensions that schema holds.
  A sequence no column owns, such as `merge_window_queue_requests` of `20261129073743_pull_request_window_facts.up.sql`, outlives the tables, and a migration that creates it again on a database emptied without it would fail on it.
  It returns the status of its `psql`, so the caller ends the run in its own words (`|| fail "could not empty the database's public schema"`).
  The cluster's master role installs `vector` (`0072_embeddings_core.up.sql` takes it as given with `create extension if not exists`), and the role a run connects as need not be that role.
  A `drop schema public cascade` would remove `vector` with the schema and leave a database no build can migrate.
  A Legion pod's test server is one such case: every database made from its `template1` holds `vector`, and its login may not create it again.
  Its callers include [`verification-results.sh`](../verification-results.md#verification-resultssh), [`typed-block-parity.sh`](../typed-block-parity.md#typed-block-paritysh), [`dispatch-claimant-delivery.sh`](../dispatch-claimant-delivery.md#dispatch-claimant-deliverysh), [`answers-cursor.sh`](../answers-cursor.md#answers-cursorsh), [`check-states-publish.sh`](../check-states-publish.md#check-states-publishsh), [`architecture-kinds.sh`](../architecture-kinds.md#architecture-kindssh) and [`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh)'s `two_builds_reset_database`.

`require_loopback_dsn`, `run_database_url` and `run_database_postgres_url_env` share one call to `lib/loopback-dsn.py`, which takes the DSN from the environment of a command substitution's own subshell, so no process list holds the password.
Every helper here turns the shell's xtrace off for itself (`local -`), so a run under `bash -x` traces no DSN and no connection string from inside one.
A caller whose DSN is the value of NAME itself passes NAME alone, to `require_loopback_env`, `run_database_url_env`, `run_database_postgres_url_env` or `psql_env`; a caller that keeps the DSN or a connection string in a variable of its own traces it wherever it expands that variable with xtrace on, which is why [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) start Dispatch on theirs from a subshell that turns xtrace off first, and `envoy-session-delivery.sh --pi-sql-session` writes the URL of its second database, Oh My Pi's sessions database, into Oh My Pi's DSN file from such a subshell too.
