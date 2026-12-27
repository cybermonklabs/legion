# store-precheck.sh

- `store-precheck.sh`

  the candidate `legion store precheck` and the candidate daemon's boot backstop, on PostgreSQL stores that real daemons of an older commit produced:
  the command refuses or answers not known where an upgrade would lose provenance, it reads only through the local proxy when told to, it opens one read-only transaction and writes nothing, an old daemon keeps serving while it refuses, and the candidate's boot refuses the same stores before any schema change

```sh
TMPDIR=<short scratch directory> bash scripts/e2e/store-precheck.sh \
  --old-commit <predecessor> \
  --candidate-tree <checkout> \
  --pg-bin /usr/lib/postgresql/18/bin \
  --evidence <empty directory> \
  [--release-commit <published release tag>] [--fixtures <directory of dumps>] [--cases <name>,...]
```

Tools: `go`, `git`, `tar`, `jq`, `psql`, `pg_restore`, `curl`, `python3`, `unshare`, `ip`, `sha256sum`, `od`, `rev`, `tmux`.
Cases: `clean`, `second-project`, `already-applied`, `unreachable-proxy`, `wrong-password`, `missing-file`, `invocation`, `loopback-proxy`, `boot-late-finding`, `fixture-<dump>` (or `workflow-stores` without dumps), `leak-scan`.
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
`binaries.json` names each build's commit and the SHA-256 of each binary.

## The private server

The run makes its own PostgreSQL cluster with `initdb` under a `mktemp -d` of `TMPDIR`, and stops it by the postmaster's PID at every exit.
The cluster listens on a unix socket in a directory of its own (mode 0700) and on no TCP port.
`template1` holds `vector` and `pg_textsearch`, and the server preloads `pg_textsearch`, as the daemon's migrations need.
The fixture login has a password the run makes, checked with `scram-sha-256`, so a wrong password is refused; the operating-system user is the server's superuser, trusted on the socket, and reads back each store.
Each case makes its own database, owned by the fixture login.
The server logs every statement (`log_statement=all`, with `application_name` in `log_line_prefix`), and writes the same log as JSON lines, which the run reads.
After the server stops, the run copies its logs to `postgres/` in the evidence directory.

The fixture password holds `:`, `@`, `/` and `%`, so its plain and URI-escaped forms differ.
No command line of the run holds it: a daemon takes its DSN from its environment (`LEGION_POSTGRES_DSN`, through `start_kept --setting`), the command reads its DSN file, and `pg_restore` reads `PGPASSWORD`.

## The daemons

An old daemon is the old commit's `legion start` with a minimal config, the tmux and plugin set-up of [`lib/daemon-rig.sh`](lib/daemon-rig.md) and a port that a [`lib/held-port.py`](lib/held-port.md) keeper holds, as `epoch-gate-two-daemons.sh` starts one.
It serves when `/healthz` answers.
The candidate daemon starts the same way.
Its boot passes the backstop when it serves; it refuses when it exits non-zero without serving, and the run then reads `schema_version` (its row count, newest version and a digest of every version) and a fingerprint of the schema (the columns, indexes, constraints, functions and triggers of `public`) before and after the boot, which must be equal.
The boot must also log an error line that names the status, the error and every finding's condition, issues and projects that the command printed for the same store.
No case inserts or changes a row of an application table: SQL is only for readback.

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

- in the server's log of its sessions, exactly one `BEGIN` (or `START TRANSACTION`) that is `REPEATABLE READ` and `READ ONLY`, no statement that writes (a data or schema change, a sequence step, an advisory lock, a signal to a backend), and no error

## The output contract

Every run of the command that the contract calls valid must exit 0, 2 or 3 with stderr empty and stdout one JSON object and one LF, whose keys are `status`, `checks`, `findings`, `error` and `suspension_versions` in that order, whose checks are `writer_census`, `legacy_agent_waits`, `obsolete_holds` and `suspension_preservation` in that order, each with `name` and `status`;
the status must be the first refused, unknown or uninitialized check's (`clean` where there is none), the exit status the status's (0, 2, 3), `error` set exactly when the status is unknown, no finding when it is clean, and each finding's issues sorted and distinct.
Where the command lists the lossy suspension versions, there are four, ascending; each one's `applied` is what the store's `schema_version` holds, its `history` is `unavailable_history` when applied and `not_applied` otherwise, and, with `--candidate-tree`, each is a migration of the candidate.

## The cases

Each item below names a case, then what it runs and what must hold.

- `clean` — an old daemon of `PROOF` boots on an empty database and serves

  with it live, the command through the proxy exits 0, `clean`, and its own hold is no finding, and the old daemon still answers health; after it stops, the command exits 0 again; then the candidate daemon boots on the store, serves, and its migrations grow `schema_version` and record every version the command listed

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

- `boot-late-finding` — after the command passed on a clean store with the old daemon stopped, an old daemon of `OTHER` starts on it

  the candidate daemon of `PROOF` refuses at boot before any schema change, `OTHER` still answers health, and a command run afterwards exits 2 naming `OTHER`, which the boot's log line names too

- `fixture-<dump>` — each dump of `--fixtures`, restored with `pg_restore --exit-on-error --no-owner --no-privileges` as the fixture login into its own database, leaving out the extensions `template1` already holds

  the store must name one project in `daemon_boot`, and the run reads the store's own condition: the issues of suspended claims for `suspended-claims`, the issues of the nonzero rows of the candidate's `obsolete_holds_precheck.sql` for `obsolete-holds`, and the running tasks at a legacy agent wait that `20261218200127_legacy_agent_waits` reads for `legacy-wait`; a readback that finds nothing makes the case UNKNOWN.
  Where the store holds every migration of the old commit, an old daemon serves it while the command runs and must still answer health after the refusal; otherwise the old daemon would migrate it first, and the receipt says so.
  The command exits 2 and names every issue of the condition (for `legacy-wait`, only issues of that population, and at least one); the candidate's boot refuses before any schema change and logs why

- `leak-scan` — the fixture's user, password, wrong password, socket directory, decoy host, `fixture-host.example`, every database name and every DSN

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
