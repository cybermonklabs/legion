-- 20261223091128_refs_decisions_forms_owed_mirror.up.sql
--
-- The mirror of refs_decisions_forms_owed, an owed-record queue keyed (kind, id) and a pair of its
-- rows, which a refs_forms_owed delete relays to and settleRelayedFormsStatement settles: a moved
-- post on an issue owes its ('comment', id) row exactly while it owes its ('message', id) row, with
-- enqueued_at as it is, and a settle of either settles the twin in the writer's transaction
-- (mirror_owed_queue, mirror_owed, 20261223091100). The relay itself returns under the mirroring
-- guard (20261223091101), so only the writer's own delete relays and this pair carries the relayed
-- row. A post with no issue has no twin. The twin's write fires this trigger again under the guard,
-- which returns at once.
--
-- `create trigger` takes SHARE ROW EXCLUSIVE on refs_decisions_forms_owed, which holds the table's
-- writes, not its reads, for the moment of the catalog write, and reads no row. Half a second,
-- shorter than deadlock_timeout, makes this migration give up first with 55P03, having applied
-- nothing, and the runner tries it again within its retry budget (internal/pgmigrate/doc.go). The
-- release before this one never sets the mirroring guard, and the trigger writes only the twin of
-- the row its write made, so that release serves on this schema; rolling back past it is its
-- .down.sql.
set local lock_timeout = '500ms';

create trigger refs_decisions_forms_owed_mirror after insert or update or delete on refs_decisions_forms_owed
  for each row execute function mirror_owed_queue();
