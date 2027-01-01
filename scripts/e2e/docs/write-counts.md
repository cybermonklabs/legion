# write-counts.sh

- `write-counts.sh --output <empty absolute directory>`

  The check `cf-write-counts` of the write counts of `embeddings` (`embeddings_write_counts`, migration `20261224022140_embeddings_write_counts`, and the triggers the maintenance sweep installs), against real `envoy-dispatch` processes built from the checkout and against thirteen compiled wrong builds.

It builds the server and `cmd/dispatch-write-counts-test`, writes each wrong build's changed sources and `go build -overlay` file with the driver's `--mode mutants`, and builds a server and a driver from each, so a wrong build's driver runs that build's own install code.
A wrong build that changes the migration is built without the baselines that cover it: `migrate` refuses a baseline whose covered file changed, and an empty database takes the baseline's SQL in place of the file.
The driver's `--mode cases` makes a scratch database for each case on `DATABASE_URL`'s server, runs the `migrate` of the server under test on it, starts that server, and drives the case through SQL, reading every row each statement adds to the table.
Every case but `i` and `g` starts once its server logged the triggers in place, which its maintenance pass does a minute after the boot.
The cases:

- `i` boots a server, waits for the triggers, and runs the removal script, so the database is one migration behind; it starts a writer that knows nothing of the counts, as the build before writes, which inserts every 100 ms throughout, and a session of its own takes `SHARE UPDATE EXCLUSIVE` on `embeddings`; it boots two servers, which must serve within two minutes, waits for a refused install attempt in their logs, and reads no trigger; it lets the holder go, waits for a server's line that the triggers are in place, and reads `pg_trigger` and the coverage start; it waits for a write whose transaction started at or after the coverage start, and reads that no write that committed before the coverage start is counted and that every write whose transaction started at or after it is; then it stops both servers, so no maintenance pass runs beside its own attempts, and reads that neither logged a duplicate trigger; it drops the triggers, makes the database refuse the UPDATE trigger with an event trigger, and runs one install attempt, which must fail and leave no trigger and no coverage start; it drops the triggers again and runs two install attempts at once, the server's own install function, since the maintenance lease runs one server's attempt at a time, both released together just before their lock by a pgx tracer on the driver's pool, which must each end in success or already installed, never `duplicate_object` (`i/race_duplicate_object`), with one creator, one coverage start and three triggers carrying it (`i/race`).

- `triggers` reads `pg_trigger` for the three statement-level triggers, their transition tables and the one coverage start their comments record.

- `a` commits an insert, an update that replaces the vector, one that gives a row with no vector its first one (`update_embed`), one that sets a vector to null (`update_vector`), one that keeps the vector, the statement of the queue's settle copied from `embedqueue` (whose own call of it runs in `embedqueue`'s tests), a delete, an `INSERT ... ON CONFLICT DO UPDATE` that inserts one row and updates another, and the insert and two title writes of an issue, whose content trigger runs the enqueue, each in a transaction of its own, and reads that each statement adds one row for each class it wrote, with its count, at its transaction's `now()`, and no other row.

- `b` makes `a`'s direct writes of `embeddings`, without the issue's, in a transaction that rolls back, and reads that the table holds the rows it held.

- `c` replaces one row's vector in a transaction that starts before the next hour boundary of the database's clock and writes a second after it, then in a transaction after the boundary, and reads one vector change at each transaction's start and one in each hour; a first transaction that started after its boundary is rolled back and the next boundary tried, at most three times; it then deletes the row, for (d), and reads one delete at its own start and the two vector changes where they were.

- `e` commits two writers' updates of two rows at once and reads both counted.

- `f` stages count rows past two hours and in hours that ended more than 35 days ago and waits, at most four minutes, for the server's own maintenance sweep, then reads, against totals worked out from the staged rows alone, that each hour and class kept its total, folded to one row, and that the expired hours are gone; a sweep that never ran is an error, not a rejection.

- `g` holds `embeddings` as `i` does once the triggers are in place, stops the server, as a rollback to the build before does, and reads that the stop ended, that the triggers, the function and the table are in place, and that writes of the build rolled back to commit within two seconds and are counted.

The head runs every case, and must pass each.
Each wrong build runs the one case it must fail, and must exit 1 with every predicate it must fail among the case's failures, no failure outside those and the ones it may also fail, and no other error:

- `in-migration` (the migration creates the triggers) fails `i/serves_behind_holder`.

- `own-transactions` (each trigger created in a transaction of its own) fails `i/atomic`, and may also fail `i/race`, `i/race_duplicate_object`, `i/coverage_start`, `i/previous_build` and `i/pg_trigger`.

- `no-recheck` (the triggers created without reading `pg_trigger` again inside the transaction) fails `i/race_duplicate_object` on the second attempt's `duplicate_object`, and may also fail `i/race`.

- `no-recheck-retried` (the same, with the attempt retried once on `duplicate_object`, so the caller sees no error) fails `i/race_duplicate_object` through the driver's tracer, which keeps every statement that ended in `duplicate_object`, and may also fail `i/race`.

- `separate-transaction` (counts through `dblink`, which commits on its own) fails `b/rollback`.

- `embedded-at` (classifies an update by `embedded_at`) fails `a/settle`, and may also fail `a/update_vector_null`.

- `first-vector-as-vector` (counts a first vector as `update_vector`) fails `a/update_embed`.

- `hot-flag` (classifies by the statement's HOT updates) fails `a/update_keep`, `a/settle`, `a/upsert_update` and `a/enqueue_update`, and may also fail `a/update_embed`.

- `no-insert-trigger` fails `a/insert`, `a/upsert_insert` and `a/enqueue_insert`.

- `write-time` (stamps each count when its trigger writes it) and `read-time` (writes each count at `infinity`, which no sweep deletes or folds, and stamps it when the next sweep reads it) each fail `c/first_transaction`, `c/second_transaction`, `c/hourly` and `d/delete`; before it reads a statement's rows, the driver waits, at most three minutes, until every row holds a finite time, and a row that does not is an error of the run.

- `rollup-drops-class` (its sweep drops one class's sums) fails `f/totals`.

- `null-chunk-kept` (takes a null TOAST value as a kept vector) fails `a/update_vector`, and may also fail `a/update_embed` and `a/update_vector_null`.

Case `c` waits for an hour boundary, more than an hour where it retries; the head, `write-time` and `read-time` wait for it at once, and the other wrong builds run meanwhile, one at a time, so at most fourteen servers share the scratch server.
Each case writes `verdict.json` and its evidence under `arms/<build>/<case>/`, each server's log under its own directory there, keeps its database where it fails, and drops the database where it passes; `verdict.json` at the top names the head and every wrong build rejected, and the run fails unless it rejected every wrong build `wrong-builds.tsv` names, at least one.
The script stops every driver still running when it exits, and each driver stops its servers; a server that exited before its driver stopped it, or exited any way other than by the SIGTERM the driver sent, fails its case with an error, which holds the last error of the server's log where the server never served or exited while the driver waited for its triggers.
Needs a builds Job with `go`, `git`, `jq`, `python3` and `sha256sum`, a disk-backed `TMPDIR`, and `DATABASE_URL` naming a loopback PostgreSQL 18 with pgvector, `dblink` among its extension files, `pg_textsearch` preloaded (`pg_textsearch.compress_segments=off` for pg_textsearch 1.5.1), local socket logins trusted for `dblink`, and `max_connections` of at least 2,000 (fourteen servers whose pools may each open up to 126 connections, and the driver's); its login is a superuser, which creates databases, extensions and the event trigger of case `i`.
Never run it in an issue pod or on a GitHub-hosted runner.
