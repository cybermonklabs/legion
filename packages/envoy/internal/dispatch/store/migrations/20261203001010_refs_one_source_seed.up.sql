-- 20261203001010_refs_one_source_seed.up.sql
-- How far the walk that seeds 20261203001000's refs_one_source_owed has got, and nothing else:
-- one row holding a keyset cursor for each of the queue's four source kinds, in the order the
-- walk takes them, and whether the walk has finished. This migration owes no source and reads
-- one row of each source table, through `exists`, so it reads no large table, takes no lock that
-- grows with any table, and commits in milliseconds.
--
-- The walk is store.WalkRefsOneSourceSeed, which the reference drains' loop calls once a pass
-- while this row says it is not done (docs.Service.RunRefsFormsReconciliation, lease
-- docs.RefsDrainsLease). Its first statement locks the cursor and reads the next batch
-- of that kind, including which sources to owe. Its second statement inserts those ids
-- in order and advances the cursor, moves to the next kind, or records the walk done.
-- Boot waits for none of it, one process walks at a time, and a write of a source the
-- walk owes can wait only after the second statement inserts its key.
--
-- The walk is no migration because a migration is one transaction (store/store.go
-- applyMigrationOnce), and one statement over the whole corpus reads every comment body, every
-- ask's parts and every document's latest markdown, the last of them from artifact_versions, 5.2
-- GiB on production: that same read, written as the document_search fill's one statement,
-- measured 35.5 s over 40,000 documents on a production-shaped database (artifact_versions 3337
-- MB, 200,000 versions, 20261101182501's measurement). Every row such a statement owes stays
-- uncommitted for its whole length, and the triggers of 20261203001001-20261203001009 are live
-- before it, so a write of a source it has owed waits for the whole statement: that write's
-- trigger meets the (kind, id) key the statement holds. The writer holds its source's owner lock
-- while it waits, every other write on that owner queues behind it, and an API writer sets no
-- lock_timeout. A writer that touches two stored sources in the reverse of the statement's order
-- deadlocks with it (40P01), which the migration runner does not retry, so the migration and the
-- boot behind it fail. A seed batch's reads hold no owed key. Its 500 ms lock_timeout
-- limits each lock wait; the statement that inserts the keys also has a 400 ms
-- statement_timeout that counts all waits together. On either timeout (55P03 or 57014)
-- the batch rolls back before a writer waiting on a key it inserted reaches its
-- deadlock check, and the next pass retries the batch.
--
-- One row, as 20261101182501's cursor is one row, and the same singleton primary key keeps it
-- one. Each kind carries a keyset cursor of its own, because each kind walks its own table in
-- that table's id order: the highest id of that table the walk has covered, the all-zero uuid
-- before that kind's first batch, which sorts below every id the database generates because
-- Postgres orders a uuid by its sixteen bytes, and null once the walk has read the kind to its
-- end, so the kind the walk is on is the first cursor that is not null. The document kind's
-- cursor is document_id and not artifact_id: it is a position in the walk and no record of a
-- document, so a document's removal leaves it where it stands, as it leaves
-- document_search_backfill.artifact_id, which api's removal census exempts for that reason.
-- done is what a pass reads and stops on, so a pass after the walk has finished costs this one
-- row and no read of a source table.
--
-- A database that holds no source has nothing to walk, so this migration records the walk done
-- itself, as 20261201082431 records its fill done: a new database - CI's, testpg's, an issue
-- pod's, and the one cmd/dispatch-seed writes with this build's rule - owes no walk. Each
-- `exists` below stops at the first row of its table, and the document arm reads artifacts
-- rather than artifact_versions, the 5.2 GiB table no migration should plan a read of
-- (20261201082431's reason). A database holding sources that the rule changes nothing of records
-- the walk not done, and the walk then finds nothing to owe: the cost of a wrong answer here is
-- one short walk, where a wrong done would leave stored text unowed for good. A source written
-- after this migration is owed by its trigger, which is live before it.
create table refs_one_source_seed (
  singleton boolean primary key default true check (singleton),
  comment_id uuid default '00000000-0000-0000-0000-000000000000',
  ask_id uuid default '00000000-0000-0000-0000-000000000000',
  message_id uuid default '00000000-0000-0000-0000-000000000000',
  document_id uuid default '00000000-0000-0000-0000-000000000000',
  done boolean not null default false
);

insert into refs_one_source_seed (done)
select not held.stored
  from (
    select exists (select 1 from comments)
        or exists (select 1 from asks)
        or exists (select 1 from messages)
        or exists (select 1 from artifacts)
        as stored
  ) held;
