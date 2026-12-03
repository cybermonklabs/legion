-- 20261116140001_ask_tuples_stored.up.sql
--
-- Since when the store holds what each ask states:
--   ask_tuples_stored   one row for each ask whose facts a write of this release stated in the
--                       node and tuple store, under the ask's id, with tuples_stored_at, the moment
--                       of the last such write, in the transaction that wrote it: the ask's
--                       created_at, written by its create (api's createAskFor and openApprovalAsk,
--                       docs' createAskBlock, the seed's writeAsks) right before its asks row, and
--                       an answer's own moment, written by the answer's write right before the
--                       update of asks that writes the answer (asks.Settled.Queue). An ask an
--                       older build created has no row here until the backfill's ask pass writes
--                       one (graphcensus' asksOwedPass).
--
-- It is the ask's marker for what the store holds of the ask's own writes, which the trigger on
-- asks (user_threads_ask, migration 0096, as 20261116160001 replaces it), the answer writers and
-- the backfill read. It is a moment rather than a flag because an answer sets it again at its own
-- moment, which is how an answer an older build wrote is told apart from one this release wrote.
-- graph_edges does not read it: the ask's citations are told apart row by row (refs.tuples_stored,
-- migration 20261116135959). It names no node column: an ask's node columns, where a sibling child
-- adds them, say which node the row projects, not whether its tuples were stated.
--
-- A table of its own, and not a column of asks: adding a column takes ACCESS EXCLUSIVE on the
-- table, which holds off every reader of it too, and asks is one of the tables that long reads
-- hold, so no migration takes that lock on it.
--
-- The foreign key is deferrable and initially deferred, so it is checked when the transaction that
-- writes the row commits, not when the row is written. That is what lets a create write its row
-- here before it inserts the ask: user_threads_ask runs after each insert into asks and reads this
-- table, so the row must stand when the ask's insert fires it, or the trigger would take the ask
-- for an older build's and write its asker's thread row itself, beside the one inboxwrite.Record
-- writes in Go. That order needs neither the trigger moved to fire later, which would drop it and
-- create it again, and a drop takes ACCESS EXCLUSIVE on asks, nor a session setting the trigger
-- reads, which a test's connection that writes an ask as an older build does would carry too. The
-- key cascades a deleted ask's row with it.
--
-- The table is new and holds no row, and no existing ask has a row here, which is true of each,
-- since no writer before this one stated an ask's facts. The foreign key takes SHARE ROW EXCLUSIVE
-- on asks for its catalogue write and holds it until the migration commits, at once, since no
-- statement after it waits on anything: the lock waits only for the writers of asks, and for no
-- reader, and holds off each writer queued behind it for that write alone. No statement takes
-- ACCESS EXCLUSIVE on asks, and none takes a lock of another table but the new one, so the
-- migration closes no cycle with an ask write of the release still serving. Half a second bounds
-- the wait, as 20261122075823 bounds its own: past it the migration fails with 55P03 having
-- applied nothing, the writes go on, and the runner applies it again
-- (pgmigrate.LockTimeoutAttempts). The release before this one never reads or writes the table,
-- so the two roll side by side; rolling back past this migration is an image rollback alone, and
-- the table left behind is read by nothing of that release.
set local lock_timeout = '500ms';

create table ask_tuples_stored (
  ask_id uuid primary key references asks (id) on delete cascade deferrable initially deferred,
  tuples_stored_at timestamptz not null
);
