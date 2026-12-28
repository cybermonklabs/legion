-- 20261225063000_document_block_spans.up.sql
-- Expand-phase schema for bounding document_block_texts by storing each block text of a version
-- either whole or as a rune span of a longer text of the same version (document_block_spans).
--
-- document_block_texts (0121) holds, for each version, the whole text of each block whose text
-- changed and a row with no text for each block it dropped. This migration and
-- 20261225063001_document_block_spans_copy ship in the first of two releases that store the block
-- texts in document_block_spans in place of document_block_texts, as the store's rule splits a
-- drop (store/README.md: make a schema change in two releases); the release after this one drops
-- document_block_texts.
--
-- document_block_spans stores each block text of a version once: a row whose text another row of
-- the same version contains stores only the block id of a row that holds it (held_in) and where it
-- stands in that row's text, in characters (start and length), and every other row stores its own
-- text (refs.HoldTexts). This migration creates that table with its index
-- document_block_spans_held_in, the view document_block_history, which every reader of a block
-- text reads and which in this release reads document_block_texts alone, the table
-- document_block_spans_owed, the function write_legacy_block_texts, and two statement triggers on
-- document_block_texts that run owe_block_texts_copy(). It copies, refuses and rewrites no
-- existing row.
--
-- This release writes each block text to both tables in one transaction: to document_block_spans
-- in its stored form, and whole to document_block_texts through write_legacy_block_texts. It
-- deletes no row of document_block_texts, so the release before reads every block text while the
-- release rolls and after a rollback. A write of document_block_texts by the release before makes
-- the triggers name its document in document_block_spans_owed, or raise its generation there, in
-- the same transaction, and the copy (20261225063001's header) copies what they name.
--
-- The release that drops document_block_texts carries two migrations, whose SQL is in
-- internal/dispatch/store/testdata/ and which this release's tests apply. The first, C1
-- (block_texts_contract_1_drained.sql), adds three validated constraints on two small tables, so
-- it refuses while one fails:
--
--   - document_block_spans_owed_drained, check (false) on document_block_spans_owed, refuses while
--     any document is owed a copy. From its commit on, a write of document_block_texts by an
--     earlier release fails, since its trigger's insert fails the constraint, so no text is
--     written to the old table alone.
--   - document_block_spans_copy_done refuses while copied_at or verified_at is null: while the
--     copy's sweep or its verification sweep has not ended.
--   - document_block_spans_copy_every_process_registered, check
--     (block_texts_contract_unregistered_processes() = 0) on the copy's one row, refuses while any
--     row of server_processes, live or not yet pruned, has no server_process_block_spans row: a
--     process of an earlier release. C1 creates that function, which counts those rows, sets no
--     setting and reads no catalog. This guard runs once, as C1 adds it: Postgres checks the
--     constraint while C1's add constraint runs, over the server_processes rows C1's snapshot
--     holds, so a process that registers after that statement is not counted, and C1 then drops
--     the constraint again with its function in the same migration. C1 drops them because a dump
--     taken between C1 and C2 must restore: nothing C1 leaves reads another table, so the dump
--     restores, under pg_restore --jobs, whatever order the restore loads the tables in
--     (TestADumpTakenBetweenC1AndC2RestoresInParallel). No fence stands on server_processes
--     after C1.
--
-- C1 alters no table that every page reads. A process of a release before this one can therefore
-- still register between C1's commit and C2's. From C1's commit on, that process's legacy write
-- fails at document_block_spans_owed_drained, and once C2 has committed, each of its reads and
-- writes of a block text fails, since document_block_texts is gone. That window is accepted, as is
-- a rollback past two releases, to a release before this one, which fails the same way. The
-- second release removes the old table once no process serves it, and the guard checks that as C1
-- adds it; a standing fence after it would guard only against a build from before this change
-- that starts after the contract, which is such a rollback, and the two-release rule does not
-- support it.
--
-- C1's explicit precondition query,
-- internal/dispatch/store/testdata/block_texts_contract_1_drained.census.sql, counts the owed
-- documents, plus 1 unless the copy row has copied_at and verified_at set, plus the rows of
-- server_processes, live or not, with no server_process_block_spans row. It counts those rows
-- itself, since C1's guard function does not exist before C1. No pre-deploy migration census runs
-- it: it is the first of the three reads below, which must hold before the pull request that
-- carries C1 and C2 merges. The query also counts 1 where the copy row is missing, a state C1's
-- checks on that table pass, since a check validates no row. Boot applies C1 without the query, so
-- on a database restored from a backup taken before the copy ended, C1 fails the boot, naming its
-- constraint, until this release has run the copy there. The second migration, C2
-- (block_texts_contract_2_drop.sql), replaces write_legacy_block_texts with an empty body and
-- document_block_history with a view over document_block_spans alone with the same columns, and
-- drops document_block_texts with its triggers, owe_block_texts_copy(), document_block_spans_owed
-- and document_block_spans_copy.
--
-- TestBlockSpansMigrationsRunThroughTheCurrentRunner applies this migration and 20261225063001
-- through the boot's runner, and C1 and C2 through its pgmigrate.Locking.Exec, each in a
-- transaction of its own, over a database whose document_block_texts holds rows. A failure rolls
-- each of the four back whole, and a refused version record rolls back the statements of the
-- migration it records. document_block_texts keeps its file and each row's xmin and values through
-- the two migrations and C1. Neither migration nor C1 copies a row; the copy does.
-- TestNoBlockSpansMigrationLocksServerProcesses applies the same four through
-- pgmigrate.Locking.Exec, its first lock included, and reads pg_locks before each commits: none
-- holds a mode on server_processes above ACCESS SHARE, and C1 holds exactly ACCESS SHARE, its
-- guard's read.
--
-- A process of an earlier release reads document_block_texts by name, so the pull request that
-- carries C1 and C2 merges only once three reads, made after this release serves, hold:
--
--   1. C1's explicit precondition query answers 0.
--   2. server_processes holds no row, live or not, without a server_process_block_spans row: a
--      process whose heartbeats fail drops out of processes.Live while it still serves, but its
--      row stays until it shuts down or the prune deletes it after processes.PruneAge, 10 minutes.
--   3. Every pod of the Dispatch namespace (defaultDispatchNamespace,
--      packages/envoy/infra/gcp/dispatch.go) that runs the Dispatch server, a terminating one
--      included, runs the image of a release that carries 20261225063000:
--        kubectl -n dispatch get pods -o jsonpath='{range .items[*]}{.metadata.name} {.metadata.deletionTimestamp} {.spec.containers[*].image}{"\n"}{end}'
--      This read sees a process whose row the prune deleted while its pod still serves.

create table document_block_spans (
  artifact_id uuid not null references artifacts (id) on delete cascade,
  block_id text not null,
  -- Version matches document_block_texts.version and the integer writer argument.
  -- squawk-ignore prefer-bigint-over-int
  version integer not null,
  text text,
  held_in text,
  -- Character offsets use PostgreSQL substr's integer argument.
  -- squawk-ignore prefer-bigint-over-int
  start integer,
  -- Character lengths use PostgreSQL substr's integer argument.
  -- squawk-ignore prefer-bigint-over-int
  length integer,
  primary key (artifact_id, block_id, version),
  foreign key (artifact_id, held_in, version) references document_block_spans (artifact_id, block_id, version),
  check (text is null or held_in is null),
  check ((held_in is null) = (start is null) and (start is null) = (length is null)),
  check (start >= 0 and length >= 0)
);

create index document_block_spans_held_in
  on document_block_spans (artifact_id, version, held_in)
  where held_in is not null;

create view document_block_history (artifact_id, block_id, version, present, text) with (security_invoker = on) as
  select artifact_id, block_id, version, text is not null, text
  from document_block_texts;

create table document_block_spans_owed (
  artifact_id uuid primary key references artifacts (id) on delete cascade,
  generation bigint not null default 1,
  -- Rehold names a document version, matching document_block_spans.version.
  -- squawk-ignore prefer-bigint-over-int
  rehold integer,
  rehold_since timestamptz
);

create function write_legacy_block_texts(uuid, integer, text[], text[])
returns void language plpgsql as $$
begin
  perform set_config('dispatch.block_texts_written_with_spans', 'on', true);
  insert into document_block_texts (artifact_id, block_id, version, text)
  select $1, t.id, $2, t.text
  from unnest($3, $4) as t (id, text)
  on conflict (artifact_id, block_id, version) do update set text = excluded.text;
  update document_block_spans_owed
  set generation = generation + 1
  where artifact_id = $1;
  perform set_config('dispatch.block_texts_written_with_spans', '', true);
end;
$$;

create function owe_block_texts_copy()
returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.block_texts_written_with_spans', true) is distinct from 'on' then
    insert into document_block_spans_owed (artifact_id)
    select distinct artifact_id from written
    on conflict (artifact_id) do update
      set generation = document_block_spans_owed.generation + 1;
  end if;
  return null;
end;
$$;

create trigger document_block_texts_owe_insert
  after insert on document_block_texts
  referencing new table as written
  for each statement
  execute function owe_block_texts_copy();

create trigger document_block_texts_owe_update
  after update on document_block_texts
  referencing new table as written
  for each statement
  execute function owe_block_texts_copy();
