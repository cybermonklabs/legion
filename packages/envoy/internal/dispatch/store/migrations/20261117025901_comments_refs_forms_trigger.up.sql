-- 20261117025901_comments_refs_forms_trigger.up.sql
-- replaces: 20261117025901_comments_refs_forms_trigger.up.sql sha256:ec72e64e818c4376f6749e8f88d8491f4f13e8527794ca79698bd385f61bd665
-- A comment any build writes is owed an index with the forms 20261117025900 adds
-- (refs_forms_owed), on the writes 20261103205038's triggers owe refs_grammar_owed for: every
-- write of the body, and of the columns that say which document a `#id` in it resolves against
-- (the anchor's artifact_id, the document or the ask that owns it, the comment it replies to, and
-- its issue). These forms resolve against none of those columns, but a build that predates them
-- re-reads the comment's whole text on each such write, and that index deletes the rows these
-- forms wrote, so each owes the text again. Whatever the text says: no cheap SQL predicate finds a
-- tab address or a document's dashboard URL. A write this build makes deletes the row in its own
-- transaction (refs.replaceRefs), so only a write of an older build stays owed.
-- The update is a trigger of its own with a WHEN of its own, and the insert one of its own, for
-- 20261103205038's reasons: `update of ... anchor` fires on every anchor write, and the anchor
-- writes of a settlement and of the block-id backfill (docs/anchor_refresh.go,
-- docs/anchor_blocks.go) re-index nothing; a WHEN clause of an insert trigger may not name OLD.
-- Its own migration, so the transaction holds comments' lock alone (0123's precedent).
--
-- Migrations `20261117025901_comments_refs_forms_trigger`,
-- `20261117025902_asks_refs_forms_trigger`, `20261117025903_messages_refs_forms_trigger` and
-- `20261117025904_artifact_versions_refs_forms_trigger` attach the functions from `20261117025900`.
-- On writes they share with `20261103205038`–`20261103205041` they use the same predicates. Each
-- transaction holds one table's `SHARE ROW EXCLUSIVE` alone. A build that predates these forms can
-- delete their edges when it re-indexes on such a write.
--
-- A writer that reads these forms settles the source's own row in the write's transaction once the
-- source's whole text and blocks have been indexed. `refs.Replacement.SettlingForms` and
-- `refs.ItemIndexing.SettlingForms` each ride in a statement of the write's batch. An earlier build
-- does not settle the row, and a write that defers blocks can also leave it owed.
--
-- These migrations touch no stored row.
-- replaces: 20261117025901_comments_refs_forms_trigger.up.sql sha256:15d17dcf17a46aaed55a3922f624414ec1b146f96de4b16aeccc4191484a2567
-- replaces: 20261117025901_comments_refs_forms_trigger.up.sql sha256:b6590b1cb68cbf3860a76d5614ca3ef968e93919f0ec75dca9e3eeceb69d7885
create trigger comments_refs_forms_owed_insert after insert on comments
  for each row execute function refs_forms_owe('comment');
create trigger comments_refs_forms_owed_update
  after update of body, reply_to, anchor, artifact_id, ask_id, issue_key on comments
  for each row when (old.body is distinct from new.body
                     or old.reply_to is distinct from new.reply_to
                     or old.anchor->>'artifact_id' is distinct from new.anchor->>'artifact_id'
                     or old.artifact_id is distinct from new.artifact_id
                     or old.ask_id is distinct from new.ask_id
                     or old.issue_key is distinct from new.issue_key)
  execute function refs_forms_owe('comment');
