-- 20261217104502_embeddings_pending_head.up.sql - where the embedding queue's reads of its due rows
-- start in embeddings_pending, so that they no longer walk the dead entries at the index's head.
--
-- Why. embeddings_pending (0072) holds the pending rows of embeddings by (next_attempt_at, kind,
-- id). A row the queue embeds leaves its entry behind, pointing to the row's dead version, until a
-- vacuum of embeddings removes it, and the queue takes its rows oldest first, so those entries
-- gather at the index's head, below every pending row. The queue's batch read (embedqueue's
-- claimBound) and its due read (nextPendingDue) walked them from the head: on the recipe's fixture,
-- with the shared buffers emptied and the files dropped from the page cache, the batch read read
-- 10,586 pages (8.2 to 8.4 s at 0.687 ms a page), and its 3.5 s bound ended it, so a cold queue
-- claimed nothing.
--
-- What changes. embeddings_pending_head holds one moment below which embeddings_pending holds no
-- entry of a pending row: each read starts there. Every writer of a pending row stamps it with its
-- own now() or later, so the batch read moves the head forward to the first pending row's
-- next_attempt_at, but never past writers_since nor its own now(), less a slack (embedqueue's
-- pendingHeadSlack). writers_since is the oldest start of a transaction open on this database whose
-- login can write embeddings, as the batch read before it found them after its snapshot, or null
-- where that read found a transaction whose start it could not read, or a prepared transaction:
-- null leaves the head where it is. The read takes those starts from pg_stat_activity, where a
-- login reads every session's start only with pg_read_all_stats (which pg_monitor includes) and
-- otherwise its own sessions' alone. It writes the row only where it can lock it at once (FOR UPDATE
-- SKIP LOCKED), so no read waits for another's. The row starts at -infinity with no writers_since:
-- the first batch read after this migration walks from the head and stores it, and the second
-- moves the head.
--
-- During a roll. The release before neither reads nor writes the table, and walks from the head as
-- it did. An image rollback needs no schema rollback.
--
-- What it costs to apply. A create table of a new table and an insert of its one row; no other
-- table is locked or rewritten.
create table public.embeddings_pending_head (
  one boolean primary key default true check (one),
  next_attempt_at timestamptz not null,
  writers_since timestamptz
);

insert into public.embeddings_pending_head (one, next_attempt_at) values (true, '-infinity');
