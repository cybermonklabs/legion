-- 20261221080710_embeddings_write_counts.up.sql: a count of the committed writes to embeddings,
-- by class and by the start of the transaction that wrote them.
--
-- Why it exists. Neither the table statistics nor embeddings' own columns tell how many writes to
-- embeddings committed in an hour, by kind: pg_stat_user_tables counts the writes of aborted
-- transactions too and does not tell an update that changes the vector from one that keeps it,
-- and embedded_at is overwritten at each embed and also set when a text with nothing to embed
-- settles with no vector (embedqueue's settledNothingToEmbed). Each class costs the HNSW indexes of
-- embeddings differently: an insert and a row's first vector add an element to each graph that
-- holds the row and kill none; a vector replaced or removed, and a delete, leave a dead element;
-- and an update that keeps the vector adds its tuple to the element it has.
--
-- The table. Each row is one class of one write statement: insert; delete; update_embed (an update
-- that gives a row its first vector, the old one null and the new one not); update_vector (one that
-- replaces or removes a vector, the old one not null and distinct from the new one); or update_keep
-- (one that leaves the vector as it was), with how many rows of that class the statement wrote (n)
-- and the start of its transaction (at, now()). The hourly counts are the rows summed by the UTC
-- hour of at and by class, so a transaction counts in the hour it started. A row is written by the
-- trigger function inside the writing transaction, so a write that rolls back leaves none,
-- whatever path wrote it. The table takes appends alone, so no two writers wait on one row. The
-- server's maintenance sweep (store.SweepEmbeddingsWriteCounts) folds the rows older than two
-- hours of each UTC hour and class into one row stamped at the hour's start, and deletes the rows
-- of the hours that ended more than 35 days ago.
--
-- The triggers. PostgreSQL takes transition tables only on a trigger of one event, so three
-- statement-level AFTER triggers on embeddings share the function below, which branches on TG_OP.
-- An INSERT ... ON CONFLICT DO UPDATE fires the INSERT trigger with the rows it inserted and the
-- UPDATE trigger with the rows it updated. The function reads only the statement's transition
-- tables, never embeddings, and appends at most one row for each class with a count above zero,
-- so at most five rows a statement. The update branch joins the old and the new rows on the
-- primary key (kind, id), which no writer changes. A vector is 6,152 bytes, and vector's storage
-- is EXTERNAL, so every stored vector lives in embeddings' TOAST table and a transition table holds
-- a pointer to it; comparing two vectors reads both from there. An update that keeps the vector
-- leaves the old row's TOAST value in the new row, and PostgreSQL never changes a TOAST value in
-- place, so where the old and the new row name the same TOAST value (pg_column_toast_chunk_id) the
-- vector is kept and neither is read. Every other row, a vector the update writes, which the
-- statement has not stored yet, or a null vector on either side, whose TOAST value is null, takes
-- the explicit tests: a null old vector and a new one is update_embed, and otherwise IS DISTINCT
-- FROM tells update_vector from update_keep. The other statement triggers of embeddings already
-- make PostgreSQL keep its old and new rows for each statement, in tuplestores that all of one
-- event's triggers share, so these triggers add the function's join and insert, not those copies.
--
-- The server installs the triggers once it serves, not this migration
-- (store.InstallEmbeddingsWriteCountsTriggers): CREATE TRIGGER takes SHARE ROW EXCLUSIVE on
-- embeddings, which waits for a vacuum to prevent wraparound, a manual VACUUM or a concurrent index
-- build on it, none of which Postgres cancels for the runner, and a migration behind one for longer
-- than the runner's retry budget fails the boot. So this migration locks no existing table: it
-- creates an empty table, its index and a function, each lock on an object it creates.
--
-- The release before this one neither reads nor writes embeddings_write_counts. Rolled back past
-- this release without the rollback script, the triggers keep appending and nothing folds or
-- deletes the rows, until this release's sweep serves again and folds that backlog.

create table public.embeddings_write_counts (
  class text not null check (class in ('insert', 'delete', 'update_embed', 'update_vector', 'update_keep')),
  n bigint not null check (n > 0),
  at timestamptz not null default now()
);

-- The sweep's reads, oldest first, and the hourly read of a span of time.
create index embeddings_write_counts_at on public.embeddings_write_counts (at);

create function public.embeddings_write_counts_append() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    insert into public.embeddings_write_counts (class, n)
    select 'insert', pg_catalog.count(*) from n having pg_catalog.count(*) > 0;
  elsif tg_op = 'DELETE' then
    insert into public.embeddings_write_counts (class, n)
    select 'delete', pg_catalog.count(*) from o having pg_catalog.count(*) > 0;
  else
    insert into public.embeddings_write_counts (class, n)
    select w.class, pg_catalog.count(*)
    from (select case
                   when pg_catalog.pg_column_toast_chunk_id(o.embedding) = pg_catalog.pg_column_toast_chunk_id(n.embedding) then 'update_keep'
                   when o.embedding is null and n.embedding is not null then 'update_embed'
                   when o.embedding is distinct from n.embedding then 'update_vector'
                   else 'update_keep'
                 end as class
          from o join n on n.kind = o.kind and n.id = o.id) w
    group by w.class;
  end if;
  return null;
end;
$$;
