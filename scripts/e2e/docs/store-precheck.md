# store-precheck.sh

- `store-precheck.sh`

  the candidate `legion store precheck` and the candidate daemon's boot backstop, on PostgreSQL stores that real daemons of an older commit produced:
  the command refuses or answers not known where an upgrade would lose provenance, it reads only through the local proxy when told to, it opens one read-only transaction and writes nothing, an old daemon keeps serving while it refuses, and the candidate's boot refuses the same stores, before any schema change when its own pre-check refuses, and inside a guarded version's transaction when a writer lands after that pre-check; on a store of the predecessor the first version the candidate lacks is guarded, so that refusal too comes before the boot applied any version

```sh
TMPDIR=<short scratch directory> bash scripts/e2e/store-precheck.sh \
  --old-commit <predecessor> \
  --candidate-tree <checkout> \
  --pg-bin /usr/lib/postgresql/18/bin \
  --evidence <empty directory> \
  [--release-commit <published release tag>] [--fixtures <directory of dumps>] [--cases <name>,...]
```

Tools: `go`, `git`, `tar`, `jq`, `psql`, `pg_restore`, `curl`, `python3`, `unshare`, `ip`, `sha256sum`, `od`, `rev`, `tmux`.
Cases: `clean`, `second-project`, `already-applied`, `unreachable-proxy`, `wrong-password`, `missing-file`, `invocation`, `loopback-proxy`, `iam-proxy`, `boot-late-finding`, `boot-late-writer`, `unknown-before-refusal`, `server-error-filter`, `server-error-control` (only when `--cases` names it), `fixture-<dump>` (or `workflow-stores` without dumps), `leak-scan`.
It runs no container: the PostgreSQL server, the daemons and the proxy are processes of the run.
It needs a kernel that lets an unprivileged user make a user and network namespace (`unshare -rn`).
The run exits 0 only when every case passed.

## Inputs

- `--old-commit` — required

  the commit whose daemon makes the stores, built from `git archive` of the commit in the checkout that holds the script.
  The rig is for the daemon that ran before the release that carries the lossy suspension migrations.

- `--candidate-tree` or `--candidate-bin-dir` — one of them is required

  the candidate: a checkout whose `packages/daemon` the run builds, or a directory that holds its `legion` (and `legiond`, where the build is split).
  A receipt names the checkout's commit and how many tracked and untracked files differ from it, since the run builds what the checkout holds.

- `--pg-bin` — required

  the directory of PostgreSQL 18's `initdb`, `pg_ctl` and `postgres`, with `vector` and `pg_textsearch` installed beside them.

- `--evidence` — required

  an absent or empty directory, where the receipts stay after the run.

- `--release-commit` — optional

  a published release, built the same way, whose daemon migrates a clean old store for the `already-applied` case.

- `--fixtures` — optional

  a directory of `<case>.dump` files (`pg_dump -Fc`) of stores that old daemons left through their own workflow, supervisor or CLI paths.
  Without it, the `workflow-stores` case reports UNKNOWN.

- `--cases` — optional

  a comma-separated subset of the cases to run.

Every build keeps its `legion` and `legiond` together, as `legion start` runs the daemon beside itself; a commit with no `packages/daemon/cmd/legiond` builds `legion` alone.
Each build uses `-trimpath`, so a binary's digest does not depend on the run's directory.
`binaries.json`, and every receipt, names each build's commit, the SHA-256 of each binary, and the migration fingerprint of the tree it came from: the number of `packages/daemon/internal/store/migrations/*.up.sql` files and the SHA-256 of the lines `<blob id> <file name>`, one for each file in name order and each ending in a line feed.
Each blob id is `git hash-object --no-filters` of the file as it stands, given by its absolute path, for every tree alike: an archive of a commit and a checkout.
For a checkout whose migrations hold no uncommitted change this equals the SHA-256 of the same lines from `git ls-tree <commit> packages/daemon/internal/store/migrations/`, so receipts compare across trees (`6ca8f1c4` gives 371 files `038977a1…`, `legion-v36.0.0` 396 `82b61825…`, `legion-v37.0.0` 397 `b3fc1965…`).
The run stops if `git hash-object` names fewer blob ids than there are files.
Given binaries carry no tree, so their fingerprint is `null`.

## The private server

The run makes its own PostgreSQL cluster with `initdb` under a `mktemp -d` of `TMPDIR`, and stops it by the postmaster's PID at every exit.
The cluster listens on a unix socket in a directory of its own (mode 0700) and on no TCP port.
`template1` holds `vector` and `pg_textsearch`, and the server preloads `pg_textsearch`, as the daemon's migrations need.
The fixture login has a password the run makes, checked with `scram-sha-256`, so a wrong password is refused; the operating-system user is the server's superuser, trusted on the socket, and reads back each store.
A second login, the IAM-style one, has no password: the server trusts it on the socket alone, as a proxy that authenticates the login trusts it.
Each case makes its own database, owned by the fixture login, or by the IAM-style login in `iam-proxy`.
The server logs every statement (`log_statement=all`, with `application_name` in `log_line_prefix`), and writes the same log as JSON lines, which the run reads.
After the server stops, the run copies its logs to `postgres/` in the evidence directory.

The fixture password holds `:`, `@`, `/` and `%`, so its plain and URI-escaped forms differ.
No command line of the run holds it: a daemon takes its DSN from its environment (`LEGION_POSTGRES_DSN`, through `start_kept --setting`), the command reads its DSN file, and `pg_restore` reads `PGPASSWORD`.

## The daemons

An old daemon is the old commit's `legion start` with a minimal config, the tmux and plugin set-up of [`lib/daemon-rig.sh`](lib/daemon-rig.md) and a port that a [`lib/held-port.py`](lib/held-port.md) keeper holds, as `epoch-gate-two-daemons.sh` starts one.
It serves when `/healthz` answers.
The candidate daemon starts the same way.
Its boot passes the backstop when it serves; it refuses when it exits non-zero without serving, and where its own precheck refused, the run then reads `schema_version` (its row count, newest version and a digest of every version) and a fingerprint of the schema (the columns, indexes, constraints, functions and triggers of `public`) before and after the boot, which must be equal; where a version's own transaction refused (`boot-late-writer`), the store must record what the boot's refusal line says it applied.
The boot must also log an error line that names the status, the error and every finding's condition, issues and projects that the command printed for the same store.
No case inserts or changes a row of an application table of a store the command reads: SQL is only for readback, and the legacy-wait oracle changes only a copy of the store that it makes and drops.

## The loopback proxy

Every run of the command runs in a user and network namespace of its own (`unshare -rn`, with `lo` up), through `store-precheck-proxy.py`.
It holds two listeners and runs the command with an empty environment but `PATH`, `HOME` and `LANG`:

- the forwarder on `127.0.0.1:5432`, the address `--through-local-proxy` connects to, which forwards each connection to the private server's unix socket and records the TLS requests, the startup parameters (the user and the database hidden), the authentication steps, the backend's PID from its `BackendKeyData` and the SQLSTATE of each server error before the session is ready

- the decoy on `127.0.0.2:5432`, the host and port each DSN file names, which closes each connection it accepts

Both count the connections they accept, and the namespace has no other way out.
The DSN files also ask for `sslmode=require`, so a command that kept the file's TLS setting in proxy mode would ask the forwarder for TLS.
For a command that reached the server, the run reads the server's JSON log from where it stood before the command, for the backend PIDs the forwarder recorded, after the server logged each one's disconnection.

A command run with `--through-local-proxy` that reached the server must show:

- at least one connection at the forwarder and none at the decoy

- no TLS request

- `default_transaction_read_only=on` in every startup message, as a parameter or in `options`, and no other value

- in the server's log of its sessions, exactly one `BEGIN` (or `START TRANSACTION`) that is `REPEATABLE READ` and `READ ONLY`, no statement that writes (a data or schema change, a sequence step, an advisory lock, a signal to a backend), and no server error, with one allowance:
  on a store older than the old commit (one that lacks the old commit's newest migration), a schema error (`42703`, `42P01`, `42883` or `3F000`) is allowed when the result has at least as many checks `unknown` or `uninitialized` as the session has errors, and its `error` is `null` or `schema`.
  A store of the old commit or newer allows no error, and a refused write (`25006`) or any other SQLSTATE fails on every store.
  The command contains a check's schema error in a savepoint and reports the check unknown, which an older store needs, since some columns a check reads do not exist there yet

## The output contract

Every run of the command that the contract calls valid must exit 0, 2 or 3 with stderr empty and stdout one JSON object and one LF, whose keys are `status`, `checks`, `findings`, `error`, `suspension_versions` and `reported` in that order, whose checks are `writer_census`, `legacy_agent_waits`, `obsolete_holds` and `suspension_preservation` in that order, each with `name` and `status`;
the status must be the one the case states for that store (`clean` with exit 0, `refused` with exit 2, `unknown` with exit 3), `error` set exactly when the status is unknown, no finding when it is clean, each finding's issues sorted and distinct, and each `reported` entry `migration`, `condition`, `rows`, `issues` (sorted and distinct) and a boolean `out_of_workflow`.
The rig never derives the status from the checks the command printed: each case states it from what it built.
A run that could not read the store has every check unknown, no finding, no version and nothing reported.
Where the command read the store, it lists at least one lossy version, ascending, each once; each one's `applied` is what the store's `schema_version` holds, its `history` is `unavailable_history` when applied and `not_applied` otherwise, and, with `--candidate-tree`, each is a migration of the candidate.
Each receipt quotes, under `reported`, the `reported` entries of every step that printed a result.

## The cold upgrade check

On every store of the old commit that records no later version, the run reads each class of the cold upgrade check: the stored stop, pause, release, queued start and wait state that the upgrade's migrations delete or rewrite, each class with the migrations that change it, whether it refuses, and its rows and issue keys, those of issues in the workflow and those out of it (`triage`, `icebox`, `backlog` or `done`).
`cold_classes_sql` in the script holds each class's predicate as the cold check has it.
Six classes refuse: `claim.suspended.operator`, `claim.suspended.controller`, `claim.suspended.kept_phase_task`, `claim.retired.stop_marked`, `claim.retired.start_outlived` and `hold.person`.
The rig leaves out the cold check's version classes and its legacy agent wait, which the command reads its own way.
After each such run of the command:

- its findings whose condition is a class must be exactly the refusing classes with rows of issues in the workflow, each with those rows and issues

- `reported` must hold exactly, each with its rows and issues and at 0 rows too: for each class that never refuses, its in-workflow rows (`out_of_workflow` false) and its out-of-workflow rows (`out_of_workflow` true); for each refusing class, its out-of-workflow rows (`out_of_workflow` true); and nothing else.
  A class read at two migrations is listed under each, and its rows and issues are summed over them before the comparison

- `reported` must be in order of migration, then of the cold check's classes, then in-workflow before out-of-workflow

- with `--candidate-tree`, each finding or entry of a class must name a migration that the class's `file:line` list names, resolved among the candidate's migrations newer than the old commit's, and `suspension_versions` must hold one of the migrations of each refusing class (`cold-classes.json` in the evidence directory holds the map).
  One entry may name a migration the list does not: `release.session_snapshot` at `20261225235258`, whose cascade deletes the session snapshots of an uncommitted idle release before `20261225235356` drops the rest, which is the one migration the cold check names for the class

## The cases

Each item below names a case, then what it runs and what must hold.

- `clean` — an old daemon of `PROOF` boots on an empty database and serves

  with it live, the command through the proxy exits 0, `clean`, and its own hold is no finding, and the old daemon still answers health; after it stops, the command exits 0 again; each run also holds every point of the cold check above; then the candidate daemon boots on the store, serves, and its migrations grow `schema_version` and record every version the command listed

- `second-project` — old daemons of `PROOF` and `OTHER` serve one database

  the command for `PROOF` exits 2, refused by the writer census, with a finding whose `projects` is `["OTHER"]`; both old daemons still answer health after it, `OTHER`'s still runs, and its leader row is unchanged.
  With `PROOF`'s daemon stopped it refuses the same way; with `OTHER`'s stopped too, it exits 3 with `writer_unknown`.
  The candidate daemon of `PROOF` then refuses at boot, before any schema change, and logs why

- `already-applied` — an old store the candidate daemon migrated, and, with `--release-commit`, another the published release migrated

  the command exits 0, `clean`, with `suspension_preservation` `already_applied` and every listed version applied with `unavailable_history`

- `unreachable-proxy` — nothing listens on `127.0.0.1:5432` in the namespace

  the command exits 3 with `connect`, every check unknown, no finding and no version, and the decoy takes no connection

- `wrong-password` — the DSN file holds a wrong password

  the command exits 3 with `permission`; the forwarder carried the attempt and recorded the server's `28P01`

- `missing-file` — the DSN file does not exist

  the command exits 3 with `dsn_file` and makes no connection

- `invocation` — a positional fake DSN (the fixture's user, password, `fixture-host.example` and database), a missing `--project`, a missing `--postgres-dsn-file`

  each exits 1 with nothing on stdout, makes no connection, and prints on stderr a usage naming `legion store precheck` and its flags, the same text all three times

- `loopback-proxy` — an old daemon serves a clean store

  the command with `--through-local-proxy` exits 0 and holds every point of the proxy above; the control, the same file without the flag, reaches the decoy and not the forwarder, and still keeps the output contract with exit 3

- `iam-proxy` — the IAM-style login: its store, an old daemon that logs in with no password, and a DSN file that names the decoy host, the database and the login, and no password

  the command with `--through-local-proxy` exits 0 on the clean store and holds every point of the proxy above, and the server asked it for no password (authentication answered at once); the control without the flag reaches the decoy and not the forwarder; after the old daemon stops, the command exits 0 again

- `require-auth` — a login whose `pg_hba.conf` entry is `password`, so the server asks for the password in clear text, reached through the local proxy (the file names the decoy host) and directly (the file names `127.0.0.1:5432`, no flag)

  in each mode, the control file restricts nothing: the forwarder records the server's clear-text request (`3`) and then the login (`0`), so the password went to the server; a file with `require_auth=scram-sha-256`, and one with `channel_binding=require`, must exit 3 with `connect` or `permission`, and the forwarder must record the clear-text request and nothing after it: no login and no refused password (`28P01`), so the command sent no password; the decoy takes no connection.
  Run against a command that drops the file's `require_auth` and `channel_binding`, every restricted step fails

- `boot-late-finding` — after the command passed on a clean store with the old daemon stopped, an old daemon of `OTHER` starts on it

  the candidate daemon of `PROOF` refuses at boot before any schema change, `OTHER` still answers health, and a command run afterwards exits 2 naming `OTHER`, which the boot's log line names too

- `boot-late-writer` — a writer that lands after the boot's own precheck and before a guarded version's transaction, with a control

  The pause point is the migration lock (`pg_advisory_lock(1208001)`), which a session of the run holds; the run starts the candidate daemon and waits until `pg_locks` shows it waiting for that lock, which it reaches only after its precheck passed.
  Control: on a clean old store of `PROOF`, the run releases the lock with no late write, and the candidate serves and records every candidate version the store lacked.
  Then, on a second clean old store, while the candidate waits, a real old daemon of `OTHER` starts and serves, and the run releases the lock.
  The candidate must refuse and exit non-zero without serving, and its ERROR line must carry `status` `refused`, a `migration` that is a candidate version the store did not record (not 0, so the refusal came from that version's own transaction), `applied_versions` equal to the versions the boot recorded, in the order it applied them, `applied` equal to their count, and `last_applied` equal to the last of them (0 where there are none); the store must record exactly its old versions and the pending candidate versions below `migration`.
  The line must also carry `recorded_versions` equal to the versions the store records after the boot, and `ways_back` naming each entry of `applied_versions` in that order as `{version, migration, way_back}`, where `migration` is the candidate tree's file name of that version without `.up.sql` and `way_back` is what the run reads from that file's header with `awk`, as the rollback guide's command reads it: true where the last paragraph of the header ends with `;`, false where it says the migration carries no way back; a header that says neither, or a version with no single file, fails the check.
  The run notes how many headers it read; where the boot applied none, `ways_back` must be an empty list and the comparison reads no header.
  A command run afterwards exits 2 with a writer census finding of `["OTHER"]`, which the boot's line names too, and `OTHER` still answers health

- `unknown-before-refusal` — an earlier check that cannot be read before a later refusal, on `suspended-claims.dump` restored

  the command for the store's project first exits 2, `refused`, with `writer_census` `clean` and `suspension_preservation` `refused` with findings; an old daemon of `OTHER` then starts and stops on the store, leaving rows of `OTHER` and no hold; the command then exits 3, `unknown`, with `writer_census` `unknown` and `writer_unknown`, `suspension_preservation` still `refused`, and exactly the findings it printed before.
  The other order, a refusal before a check that cannot be read, is the `legacy-wait` fixture below

- `fixture-<dump>` — each dump of `--fixtures`, restored with `pg_restore --exit-on-error --no-owner --no-privileges` as the fixture login into its own database, leaving out the extensions `template1` already holds

  The store must name one project in `daemon_boot`, and the run reads its conditions from the store itself.
  On a store of the old commit: the cold check's refusing classes with rows in the workflow, and the issues of the nonzero rows of the candidate's `obsolete_holds_precheck.sql`, which the command must name; and the classes that only report.
  On a store without `20261218200127_legacy_agent_waits`, the oracle is that migration itself: the run copies the store (`create database … template`), applies to the copy, each in its own transaction, every earlier migration of the candidate tree that the store does not record, and then runs the candidate's `20261218200127_legacy_agent_waits.up.sql` in a transaction it rolls back.
  Where the migration raises, the run takes the issue, task and generation its error names, clears that row's wait in the copy, and runs it again, until it raises no more; the command's `legacy_agent_waits` check must then refuse with one finding of that version whose rows are the number of rows the migration stopped at and whose issues are theirs, or, where it stopped at none, must not refuse.
  On such a store the run also reads the candidate's `obsolete_holds_precheck.sql`; where it cannot be read there and the legacy check refuses, the command must print `legacy_agent_waits` `refused` and `obsolete_holds` `unknown`, status `refused`, exit 2 and error `null`: a refusal before a check that cannot be read.
  A store with a refusing condition must make the command exit 2 and the candidate's boot refuse before any schema change and log why.
  A store with only classes that report must make the command exit 0, with those classes in `reported`, and the candidate's boot pass the backstop and migrate.
  A store that shows neither makes the case UNKNOWN.
  Where the store holds every migration of the old commit, an old daemon serves it while the command runs and must still answer health after it; otherwise the old daemon would migrate it first, and the receipt says so

- `server-error-filter` — the server-error check's filter (`server_error_filter`), the same expression the cases use, on synthetic receipts under `steps/<name>/step.json`

  it accepts a receipt with no error, and a schema error on an older store with an unknown check and no error code; it refuses a schema error with no unknown check, a refused write (`25006`), another SQLSTATE, a schema error on a store that is not older, more errors than unknown checks, and a schema error whose result names another error code

- `server-error-control` — a planted fault, run only when `--cases` names it: `suspended-claims.dump` restored, a store of the old commit, with `issues.held_from`, which `obsolete_holds_precheck.sql` reads, renamed in that copy

  the command's session must meet the `42703` it plants and report a check unknown or uninitialized, and the server-error check must fail there; the same receipt must pass when read as a store older than the old commit, which shows that the store's age alone decides

- `leak-scan` — the fixture's user and the IAM-style login, the password, the wrong password, the socket directory, the decoy host, `fixture-host.example`, every database name and every DSN

  `store-precheck-leaks.py` looks for each in its plain, URI-escaped (upper and lower hex, with and without `/` kept) and JSON-escaped forms.
  First the positive control: a seeded file per sentinel with its plain value and one per sentinel with its `jq @uri` form, each of which the scan must find under that sentinel's label; then the near-miss control, each sentinel reversed, which it must not find.
  Then it scans every command's stdout and stderr, every daemon log and every other receipt, and must find nothing.
  `by-case.json` names each file it read with its case, its step or daemon, the exit status and the hits

## What it keeps

The evidence directory holds `binaries.json`, `summary.json`, `postgres/` (the server's logs), and for each case `cases/<case>.json`, its receipt:
the binaries, each step's command, exit status, stdout, stderr, parsed result, the forwarder's and decoy's records and the server's log of its sessions, each readback with its SQL and result, each check and the notes.
`cases/<case>/` holds each step's files and each daemon's log.
`summary.json` names each case's verdict and receipt, and the processes that carry the run's mark (`LEGION_E2E_RUN`, [`lib/process-tree.sh`](lib/process-tree.md)'s `marked_processes`) while the server still runs, which must name at least the postmaster, and after the run stopped it, which must name none.

A receipt's verdict is FAIL when a check failed, UNKNOWN when a case could not make its fixture (a daemon that did not serve, a dump that did not restore, a readback that found nothing) or ran no check, and PASS otherwise.
The run exits 0 only when every case passed and no process of the run is left.
It removes its work directory and every process it started at every exit.
