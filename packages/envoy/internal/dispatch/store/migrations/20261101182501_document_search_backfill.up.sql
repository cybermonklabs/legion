-- 20261101182501_document_search_backfill.up.sql
-- replaces: 20261101182501_document_search_backfill.up.sql sha256:05606645cb093c1367571cad30a50acd7ab30dec9f54cc8f11fba882725ea66c
-- replaces: 20261101182501_document_search_backfill.up.sql sha256:08d2581e95e046ecb174b991a84045ca7a52ce62a560038d08007ccba52df50d
-- How far the fill of 20261101182447's document_search has got, and nothing else: one row
-- holding the keyset cursor and whether the pass is finished. This migration writes no
-- document_search row and reads no large table, so it takes no lock that grows with any table
-- and commits in milliseconds.
--
-- The fill itself is store.FillDocumentSearch, which the boot runs in committed batches after
-- the migrations and before the server serves (cmd/dispatch/startup_database.go). It is not a migration
-- because a migration is one transaction (store/store.go applyMigrationOnce) unless it is a single
-- concurrent index build or drop marked non-transactional (pgmigrate.ExecNonTransactional), and
-- the one statement this file used to carry - `insert … select distinct on (artifact_id) … from
-- artifact_versions` - measured 35.5 s on a production-shaped database (artifact_versions
-- 3337 MB, 200,000 versions, 40,000 documents), with every row it wrote uncommitted for those
-- 35.5 s. 20261101182454's trigger is live by the time it runs, so a version write to a document
-- the statement had already written ran `insert … on conflict (artifact_id) do update` on that
-- key and waited for the whole statement. That writer held its issue row (`for no key update`)
-- and its document's room for the whole wait, every other write on that issue queued behind it,
-- and an API writer set no lock_timeout. A committed batch holds such a key for one batch
-- instead.
--
-- One row, as 0154's cursor is one row, and the same singleton primary key keeps it one.
-- artifact_id is the keyset cursor: the highest artifact_id the pass has covered, and the
-- all-zero uuid before its first batch, which sorts below every id the database generates
-- because Postgres orders a uuid by its sixteen bytes. done is what an ordinary boot reads and
-- stops on, so a boot after the pass has finished costs this one row and no read of
-- artifact_versions at all.
--
-- `document_search_backfill` inserts one progress row and locks only the table it creates.
-- replaces: 20261101182501_document_search_backfill.up.sql sha256:d25090c2d9b4857ddb01a0e02ba6dafb31e484075759b65b652e4db80f9bc242
-- replaces: 20261101182501_document_search_backfill.up.sql sha256:bc5ec13047391e181d50673a03636880d8c399c8dd88cb0f963e9f366e498c0d
-- replaces: 20261101182501_document_search_backfill.up.sql sha256:f95afb3c86527eef8a1ea1e058bed18fd8fbc5234e3ebf7b56922ad3ced9b6cf
-- The old fill read `insert … select distinct on (artifact_id) … from
-- artifact_versions where markdown is not null order by artifact_id, number desc`. A later release
-- moved the version writer to the issue's owner lock (`store.LockOwner`); the writer described
-- above serialized on the issue row itself.
--
-- Each committed batch takes the next `store.DocumentSearchFillBatch` documents above the cursor,
-- writes their latest versions under the trigger's same guard (`on conflict (artifact_id) do update
-- … where excluded.number >= document_search.number`), and advances the cursor. A version the
-- trigger wrote meanwhile is never replaced by an older one. The batch is 1,000 documents, about
-- 0.9 ms per document on the measured shape: about a second per batch and about forty batches.
--
-- The cursor comes from the ids the batch read, not the insert's `returning`: skipped rows return
-- nothing and the cursor could stall on one. No further id marks the pass finished. The guard makes
-- batches idempotent, including with two processes filling at once.
--
-- A failure logs `slog.Error` and stops boot with exit 1, unlike the warning for the count beside
-- it (`asks_anchor_artifact_id`). The release that shipped this migration read `document_search`
-- alone for current document matches, so a process serving before the fill would omit documents. In
-- a rolling deployment the earlier release serves until the fill completes and the new process is
-- ready. The first boot waits for the fill (about 35 s on the measured production shape); the boot
-- logs each batch and the total.

create table document_search_backfill (
  singleton boolean primary key default true check (singleton),
  artifact_id uuid not null default '00000000-0000-0000-0000-000000000000',
  done boolean not null default false
);
insert into document_search_backfill default values;
