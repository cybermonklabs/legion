-- 20261223091127_block_grammar_owed_mirror.up.sql
--
-- The mirror of block_grammar_owed, an owed-record queue keyed (kind, id) and a pair of its rows: a
-- moved post on an issue owes its ('comment', id) row exactly while it owes its ('message', id)
-- row, with enqueued_at as it is, so whichever build's drain claims the post first indexes it once
-- and its settle, the row's delete, settles the twin in the drain's transaction (mirror_owed_queue,
-- mirror_owed, 20261223091100). A post with no issue has no twin: the base queues only a message on
-- an issue and reads a message row of a post with no issue as a gone source. The twin's write fires
-- this trigger again under the mirroring guard, which returns at once.
--
-- `create trigger` takes SHARE ROW EXCLUSIVE on block_grammar_owed, which holds the table's writes,
-- not its reads, for the moment of the catalog write, and reads no row. Half a second, shorter than
-- deadlock_timeout, makes this migration give up first with 55P03, having applied nothing, and the
-- runner tries it again within its retry budget (internal/pgmigrate/doc.go). The release before this
-- one never sets the mirroring guard, and the trigger writes only the twin of the row its write
-- made, so that release serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create trigger block_grammar_owed_mirror after insert or update or delete on block_grammar_owed
  for each row execute function mirror_owed_queue();
