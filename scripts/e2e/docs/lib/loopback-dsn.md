# lib/loopback-dsn.py

Prints what libpq reads from a PostgreSQL DSN, rewrites that DSN to name a run's own database, checks that Go's `net/url` reads the same host and port from it, or refuses the DSN in one line.
Python 3.9 or later, the standard library, and libpq itself, which it loads with `ctypes`.
Fifteen call sites read a DSN with it before they start anything, each of which creates, resets or drops something on the server its caller's DSN names.
Seven are proofs of their own:
[`plan-pointer-drive.sh`](../plan-pointer-drive.md#plan-pointer-drivesh), [`verification-results.sh`](../verification-results.md#verification-resultssh), [`dispatch-claimant-delivery.sh`](../dispatch-claimant-delivery.md#dispatch-claimant-deliverysh), `clean-session-stop-tmux.sh`, `envoy-session-states.sh`, [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh).
The eighth is [`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh), the harness the two two-builds proofs share, which reads `DATABASE_URL` once for `dispatch-two-builds.sh` and `dispatch-search-two-builds.sh`.
Each of those eight call sites calls it in one line, through [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` or through its `run_database_url`, which begins with the same check.
Seven of them source that file through [`lib/rig.sh`](./rig.md#librigsh), and [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) sources it on its own:

```sh
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
```

The ninth is [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh), whose `prerequisites` check reads `LEGION_TEST_PG_DSN` for each proof that makes that run, which is every entry script that sources it, with `require_loopback_env`.
The tenth is [`busy-relaunch-delivery.sh`](../busy-relaunch-delivery.md#busy-relaunch-deliverysh)'s negative control, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it builds the base commit's tree, through the copy [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh) sources.
The eleventh is [`approved-version-news.sh`](../approved-version-news.md#approved-version-newssh)'s `arguments` check, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it builds or extracts anything, through that same copy.
The twelfth is the skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`, which reads a batch's `SKILL_SCENARIOS_POSTGRES_URL` with `require_loopback_env` in `services_up`, checks there with `run_database_url_env` that a run's connection string can carry it, and gives each run's Dispatch the string `run_database_url` rebuilds, in `own_dispatch`, through the copy [`lib/rig.sh`](./rig.md#librigsh) sources.
The thirteenth is `hook-prompt-two-builds.sh`'s `prerequisites` check, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it takes the base commit's tree, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
The fourteenth is [`left-session-claims.sh`](../left-session-claims.md#left-session-claimssh)'s negative control, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it takes the base commit's tree, through the copy [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh) sources, as [`busy-relaunch-delivery.sh`](../busy-relaunch-delivery.md#busy-relaunch-deliverysh)'s does.
The fifteenth is [`merger-queued-conflict.sh`](../merger-queued-conflict.md#merger-queued-conflictsh)'s `arguments` check, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it builds or extracts anything, through the copy [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh) sources, as [`approved-version-news.sh`](../approved-version-news.md#approved-version-newssh)'s does.
`require_loopback_env` takes the variable's name rather than its value and hands the value to `require_loopback_dsn` with the shell's xtrace off, so a run under `bash -x` traces no DSN, where a caller's own line that passed the DSN would trace it.
[`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) read their DSN with `run_database_url` alone, in the step that names the run's own database, through `run_database_url_env`, which takes the variable's name in the same way.
They create and drop that database with `psql_env`, which takes the name in the same way too, and hand Dispatch the connection string `run_database_url_env` rebuilt from a subshell that turns xtrace off before it expands that string, so a run of either under `bash -x` traces no part of the DSN.
Every proof that writes a server its caller's DSN names reads that DSN with this guard before it starts anything.
That is the first of two frames for the whole-daemon proofs: this guard reads the caller's DSN with libpq in the shell, and the test binary each of them runs reads every DSN it builds from that one back with pgx inside itself (`DatabaseURL`, `packages/daemon/internal/testpg/testdb/testdb.go`).
The rationale is written once, above `require_loopback_dsn` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh): the client the run then writes that server with must be libpq too, because libpq and a URL parser read different text as the host.
That one copy also says which client each call site then writes the server with, what the pinned `github.com/jackc/pgx/v5 v5.13.0` carries for the four proofs that give Dispatch the caller's raw DSN and for the binary's own rewrites, and what a raise of that pin moves.

A caller clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` before its first connection, because this helper reads the DSN alone.
psql reads `PGHOSTADDR`, and `PGSERVICE` with `PGSERVICEFILE` name an entry of `~/.pg_service.conf` that can set `hostaddr`.
Measured with an exported entry that sets `hostaddr=127.0.0.2`: psql connected to 127.0.0.2, and the helper printed `127.0.0.1` for the same DSN.
Each of the nine proofs those eight call sites serve drops the three before its first connection: six in the sweep of the environment it does not inherit, the two two-builds proofs through [`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh), and `plan-pointer-drive.sh` in an `unset` of its own.
[`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh) unsets the three in `prerequisites`, before its own call, and [`busy-relaunch-delivery.sh`](../busy-relaunch-delivery.md#busy-relaunch-deliverysh), [`left-session-claims.sh`](../left-session-claims.md#left-session-claimssh), [`approved-version-news.sh`](../approved-version-news.md#approved-version-newssh) and [`merger-queued-conflict.sh`](../merger-queued-conflict.md#merger-queued-conflictsh) unset them before their own calls.
The skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`, drops the three in the sweep of the environment it does not inherit, before its own calls in `services_up` and `own_dispatch`.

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

`loopback-dsn.py NAME WHAT --url` prints the host as host mode does, and takes the DSN only where Go's `net/url` reads the same host and port from the DSN's own text as libpq.
[`dispatch-served-addresses.sh`](../dispatch-served-addresses.md#dispatch-served-addressessh) reaches it through `require_loopback_url` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh), and `dispatch-broker.sh` through `require_loopback_url_env`: they hand `LEGION_TEST_PG_DSN` itself to Go tests, as `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL`, which read it with `url.Parse`, give it a path and parameters of their own, and open pgx on the URL `net/url` writes back.
`net/url` reads the two DSNs above as a WHATWG `URL` does, so with host mode's answer alone those tests would make and drop databases on 10.1.2.3 and on evil.example.
Past host mode's refusals, this mode refuses a DSN that is no `postgres://` or `postgresql://` URL, from which `net/url` reads no host; a DSN that holds a `#`, where `net/url` ends the URL and libpq reads on; a DSN whose user information libpq ends at another `@` than `net/url` (libpq at the first `@` before the first `/`, `net/url` at the last `@` before the first `/` or `?`); a DSN whose user information holds a character `url.Parse` refuses there, which is any but the ASCII letters, the digits and ``-._:~!$&'()*+,;=%`` (`validUserinfo` in Go's `net/url/url.go`); and a DSN whose authority `net/url` reads another host or port from than libpq reads, or none, such as one whose `host=` or `port=` parameter libpq reads over the authority's.
The host alone is not enough: `net/url` reads the host `localhost` from `postgres://localhost?host=10.1.2.3&x=@localhost/db`, as libpq does, but starts its query at the first `?`, so the URL it writes back hands pgx `host=10.1.2.3`, which libpq read as part of the user name.
Where these checks pass, the two read one authority and one query text, so the URL `net/url` writes back names the server libpq read.
A user name or a password writes its `@`, `?` and `#`, and every other character outside that set, as its `%XX` escape (`%40`, `%3F`, `%23`).
Each `net/url` reading here was measured with `url.Parse` of Go 1.27.3.

`loopback-dsn.py NAME WHAT --dbname DATABASE` prints the connection string that gives a run its own database on the host the DSN names.
The proofs reach it through `run_database_url` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh), which all eight source.
The string is the keywords libpq reads from the DSN, with DATABASE as `dbname`, written as `dbname='…' host='…'`: the keyword/value form libpq and pgx read wherever they read a URL.
It is rebuilt and not appended to.
A `?dbname=` or `&dbname=` appended to the DSN's own text takes its separator from a `?` that can be inside the user name, where it starts no query, and it breaks a DSN whose text ends in a `?`.
A join of the DSN's server, the database and the DSN's parameters is worse: a `?dbname=other` the caller's DSN carries outranks the path for libpq and for pgx, so the run migrates `other`.
libpq reads the rebuilt string back before the helper prints it: libpq must read DATABASE as the database, the same host as the DSN names, and every other keyword as the DSN sets it.
Every value reaches that string as libpq decoded it, so this mode also refuses a value that holds a character that does not print: a newline in a password is a line break in a string the caller writes into a file, and a byte that is no UTF-8 text is a surrogate (`U+DCFF` for the byte `0xFF`) that no file carries back to psql.
A refusal names the database, the host, and every keyword libpq does not read back as the DSN sets it.

The refusals are a character that does not print in the DSN (`str.isprintable()` is false for the C0 controls, DEL, the C1 controls, the bidirectional format characters and the surrogates), a host, `hostaddr` or `service` holding a character that does not print after libpq decodes it, a DSN libpq cannot parse, a DSN with no host, a host list of more than one (libpq connects to the next host when the first does not answer), a `hostaddr` parameter, a `service` parameter (whose entry in `~/.pg_service.conf` can set `hostaddr`, which sends the connection to another address), and a host that is none of the three loopback names.
The `--dbname` mode refuses one more: any keyword whose value holds such a character, since it writes every value back.
Each refusal names what libpq read — the host, the hostaddr or the service, or else the keyword alone — and prints no other part of the DSN, because the user name and the password are in it.
It prints a value only where every character of the value prints, so a refusal is one line and writes no escape sequence to the terminal.
Each value is decoded with `errors="surrogateescape"`, which round-trips every byte, so host mode takes the DSNs libpq takes, whatever bytes a password holds: it writes no value back.
Where `ctypes.util.find_library("pq")` finds no libpq, every DSN is refused and the refusal names libpq.
There is no second, weaker check to fall back on.

`loopback-dsn.test.ts` drives the helper with this host's own libpq and asserts the answer it gave, never a pattern of the DSN:
the DSN a run is given, `localhost` and `::1`, a `host=` parameter, a host name inside the user name, an empty `hostaddr=`, the two forms with a `?` inside the user name, a second `@` inside the authority, a `?` right before the `@`, a password of bytes that are no UTF-8 text, a `%68ost=` key, a Unix-socket directory, a newline before an `&host=`, a percent-encoded newline, a percent-encoded escape sequence and a percent-encoded C1 control in the host, two hosts, a `hostaddr`, a `service`, a remote host, a DSN with no host, a DSN libpq cannot parse, and an unset variable.
It drives `run_database_url` over seven DSNs — a `?` in the user name, a host name in the user name, a DSN whose text ends in a `?`, the DSN a run is given, the two a WHATWG `URL` reads another host from, and one whose query sets `dbname` — and pins the string the rewrite answers with, which libpq has read back inside the helper.
Two more cases pin a refusal of that mode: a password of bytes libpq reads as no UTF-8 text, and a percent-encoded newline in a password.
It drives `require_loopback_url` as `dispatch-served-addresses.sh` calls it over five DSNs it takes — the DSN a run is given, one with no path, `::1`, a password whose `@`, `?` and `#` are percent-encoded, and an `@` past the path — and fifteen it refuses: the two a WHATWG `URL` reads another host from, a host parameter hidden in libpq's user name, a `?` in the user name, a `^` and a `|` in a password, a space in a password (which libpq refuses first), a `host=` and a `port=` parameter libpq reads over the authority's, an empty authority, a second `:`, an IPv4 address in brackets, a `#`, a keyword/value string and a remote host; each refusal holds no password, and every row but the first three carries one, the five whose refusal names what `net/url` read in the authority among them.

# lib/loopback-dsn.sh

The three readers a proof that writes a PostgreSQL server reads its caller's DSN with, `require_loopback_url` among them for a proof that hands the DSN itself to Go's `net/url`, and the one copy of why they ask libpq.
All three answers come from [`lib/loopback-dsn.py`](#libloopback-dsnpy), which this file addresses beside itself, so it needs nothing of its caller's.
Two more helpers sit beside them: `empty_public_schema` empties the database a run was given, so that a server migrates it from nothing, and `psql_env` runs `psql` on the DSN a variable holds.
[`lib/rig.sh`](./rig.md#librigsh) sources this file, which is how eight of the fifteen call sites [`lib/loopback-dsn.py`](#libloopback-dsnpy) counts have it: six of the first seven, the eighth ([`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh)) and the twelfth (pi-legion's skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`).
The sixth, [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh), sources it on its own, since that proof keeps an `await_port_file` and a `keep_port` of its own and sources no rig.
The ninth, [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh), sources it on its own too, and calls `require_loopback_env` in `prerequisites` for each proof that makes its run.
The tenth, [`busy-relaunch-delivery.sh`](../busy-relaunch-delivery.md#busy-relaunch-deliverysh), has it through that file, and calls `require_loopback_env` itself once more, for its negative control.
The eleventh, [`approved-version-news.sh`](../approved-version-news.md#approved-version-newssh), has it through that file too, and calls `require_loopback_env` in its own `arguments` check as well, before it builds or extracts anything.
The thirteenth, `hook-prompt-two-builds.sh`, sources it on its own, and calls `require_loopback_env` in its `prerequisites` check, before it takes the base commit's tree.
The fourteenth, [`left-session-claims.sh`](../left-session-claims.md#left-session-claimssh), has it through [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh), and calls `require_loopback_env` itself once more, for its negative control, as the tenth does.
The fifteenth, [`merger-queued-conflict.sh`](../merger-queued-conflict.md#merger-queued-conflictsh), has it through [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh), and calls `require_loopback_env` in its own `arguments` check as well, before it builds or extracts anything, as the eleventh does.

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

- `require_loopback_url VAR NAME DSN WHAT`

  is `require_loopback_dsn` for a caller that hands DSN itself to a program that reads it with Go's `net/url`: it assigns VAR the host libpq reads, or its refusal line, with the same status.
  Past that guard's refusals it refuses a DSN from which `net/url` reads another server than libpq, which [`lib/loopback-dsn.py`](#libloopback-dsnpy)'s `--url` mode says in full.
  [`dispatch-served-addresses.sh`](../dispatch-served-addresses.md#dispatch-served-addressessh) calls it on `LEGION_TEST_PG_DSN`, and `dispatch-broker.sh` through `require_loopback_url_env`; they hand that DSN to Go tests as `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL`.
  It refuses rather than rebuilds: those tests read a URL alone, so `run_database_url`'s keyword/value string is no answer for them, and a DSN it takes reaches them as the text the guard read.

- `require_loopback_url_env VAR NAME WHAT`

  is `require_loopback_url` on the DSN the variable NAME holds, read inside the function rather than passed by its caller, as `require_loopback_env` reads it.
  `dispatch-broker.sh` reads `LEGION_TEST_PG_DSN` through it.

- `run_database_url VAR NAME DSN DATABASE WHAT`

  assigns VAR the connection string that names the run's own database DATABASE on the server DSN names, so nothing the run starts writes the database the caller's DSN itself names, and returns 0.
  For a DSN the helper refuses it assigns VAR that refusal line and returns 1, the contract `require_loopback_dsn` has, so the caller chooses how the run ends.
  [`lib/loopback-dsn.py`](#libloopback-dsnpy) rebuilds that string from the keywords libpq reads and reads it back before it prints it, and NAME, the variable the caller read DSN from, starts the refusal a DSN it will not take earns.
  WHAT is what the run does on that server, in a few words.
  This mode refuses every DSN the guard refuses, and a value the rebuilt string cannot carry as well, so [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) call it in their setup step as their one read of the DSN, before any build or service

- `run_database_url_env VAR NAME DATABASE WHAT`

  is `run_database_url` on the DSN the variable NAME holds, read inside the function rather than passed by its caller, as `require_loopback_env` reads it.
  [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) call it, and so does the skill-scenario rig's `services_up`, for the placeholder database it checks a batch's URL against.

- `psql_env NAME ARG…`

  runs `psql` on the DSN the variable NAME holds, with ARG… after it, and returns `psql`'s status; the DSN is read inside the function rather than passed by its caller, as `require_loopback_env` reads it.
  [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) create and drop their run's database through it.

- `empty_public_schema URL`

  drops every table, view, routine and type of the `public` schema of the database URL names, and keeps the extensions that schema holds.
  It returns the status of its `psql`, so the caller ends the run in its own words (`|| fail "could not empty the database's public schema"`).
  The cluster's master role installs `vector` (`0072_embeddings_core.up.sql` takes it as given with `create extension if not exists`), and the role a run connects as need not be that role.
  A `drop schema public cascade` would remove `vector` with the schema and leave a database no build can migrate.
  A Legion pod's test server is one such case: every database made from its `template1` holds `vector`, and its login may not create it again.
  [`verification-results.sh`](../verification-results.md#verification-resultssh), [`dispatch-claimant-delivery.sh`](../dispatch-claimant-delivery.md#dispatch-claimant-deliverysh) and [`lib/two-builds.sh`](./two-builds.md#libtwo-buildssh)'s `two_builds_reset_database` call it

`require_loopback_dsn`, `require_loopback_url` and `run_database_url` share one call to `lib/loopback-dsn.py`, which takes the DSN from the environment of a command substitution's own subshell, so no process list holds the password.
Every helper here turns the shell's xtrace off for itself (`local -`), so a run under `bash -x` traces no DSN and no connection string from inside one.
A caller whose DSN is the value of NAME itself passes NAME alone, to `require_loopback_env`, `require_loopback_url_env`, `run_database_url_env` or `psql_env`; a caller that keeps the DSN or a connection string in a variable of its own traces it wherever it expands that variable with xtrace on, which is why [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](../dispatch-session-settings.md#dispatch-session-settingssh) start Dispatch on theirs from a subshell that turns xtrace off first.
