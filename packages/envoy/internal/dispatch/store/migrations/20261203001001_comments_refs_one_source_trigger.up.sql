-- 20261203001001_comments_refs_one_source_trigger.up.sql
-- A comment any build writes is owed an index with the one-source rule 20261203001000 adds
-- (refs_one_source_owed), on the writes 20261117025901's triggers owe refs_forms_owed for, which
-- are 20261103205038's: every write of the body, and of the columns that say which document a
-- `#id` in it resolves against (the anchor's artifact_id, the document or the ask that owns it,
-- the comment it replies to, and its issue). A build that predates this rule re-reads the
-- comment's whole text on each such write and writes back the edge of a key it wrote in code, so
-- each owes the text again. Whatever the text says: the trigger reads no body, as its two
-- forebears read none.
-- The update is a trigger of its own with a WHEN of its own, and the insert one of its own, for
-- 20261103205038's reasons: `update of ... anchor` fires on every anchor write, and a
-- settlement's anchor writes (docs/marks.go, docs/anchor_blocks.go) re-index nothing; a WHEN
-- clause of an insert trigger may not name OLD.
-- A write this build makes settles the row in its own transaction, after every insert its index
-- of the whole text made (refs.Replacement.SettlingDrainedQueues,
-- refs.ItemIndexing.SettlingDrainedQueues), so only a write of an older build stays owed.
-- Its own migration, so the transaction holds comments' lock alone (20261117025901's precedent).
create trigger comments_refs_one_source_owed_insert after insert on comments
  for each row execute function refs_one_source_owe('comment');
create trigger comments_refs_one_source_owed_update
  after update of body, reply_to, anchor, artifact_id, ask_id, issue_key on comments
  for each row when (old.body is distinct from new.body
                     or old.reply_to is distinct from new.reply_to
                     or old.anchor->>'artifact_id' is distinct from new.anchor->>'artifact_id'
                     or old.artifact_id is distinct from new.artifact_id
                     or old.ask_id is distinct from new.ask_id
                     or old.issue_key is distinct from new.issue_key)
  execute function refs_one_source_owe('comment');
