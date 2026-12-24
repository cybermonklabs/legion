-- 20261224170106_refs_one_source_owed_mirror.up.sql
--
-- The mirror of refs_one_source_owed, the live queue of the rule that gives each mention one
-- source, keyed (kind, id), and a pair of its rows: a moved post on an issue owes its ('comment', id)
-- row exactly while it owes its ('message', id) row, with enqueued_at as it is, so whichever
-- build's drain claims the post first indexes it once and its settle, the row's delete, settles the
-- twin in the drain's transaction (mirror_owed_queue, mirror_owed, 20261224170104). The relay that
-- fills it returns under the mirroring guard (20261224170105), so the twin's write relays nothing.
-- A post with no issue has no twin. The twin's write fires this trigger again under the guard,
-- which returns at once. It comes before the arm (20261224170109), as every mirror does.
--
-- `create trigger` takes SHARE ROW EXCLUSIVE on refs_one_source_owed, which holds the table's
-- writes, not its reads, for the moment of the catalog write, and reads no row. Half a second,
-- shorter than deadlock_timeout, makes this migration give up first with 55P03, having applied
-- nothing, and the runner tries it again within its retry budget (internal/pgmigrate/doc.go). The
-- release before this one never sets the mirroring guard, and the trigger writes only the twin of
-- the row its write made, so that release serves on this schema; rolling back past it is its
-- .down.sql.
set local lock_timeout = '500ms';

-- kept for one release: one-source-ref-repair
create trigger refs_one_source_owed_mirror after insert or update or delete on refs_one_source_owed
  for each row execute function mirror_owed_queue();
