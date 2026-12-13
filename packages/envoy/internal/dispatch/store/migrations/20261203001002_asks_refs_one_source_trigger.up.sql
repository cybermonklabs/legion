-- 20261203001002_asks_refs_one_source_trigger.up.sql
-- An ask any build writes is owed an index with the one-source rule 20261203001000 adds
-- (refs_one_source_owed), on the writes 20261117025902's triggers owe refs_forms_owed for: every
-- write of the question, of the options and of the answer - the ask's three parts
-- (refs.AskParts) - and of the columns that say which document a `#id` in it resolves against
-- (the document its block is on, the anchor's artifact_id, the document that owns it, its issue).
-- A build that predates this rule re-indexes every part on such a write, with the rule it knows,
-- and writes back the question's and the options' own edges for an ask a document block holds,
-- which this build keeps on the block alone, so each owes the ask again.
-- block_artifact_id is watched, as it is there, and so the settlement that gives an ask its block
-- owes it: an ask that gains a block loses its question's and its options' own edges under this
-- rule. block_id is not: a change to it owes the document's whole scope under the whole grammar
-- (20261103205039), which re-indexes the ask with every other source of that document, and
-- nothing of this rule turns on the block's name.
-- The update is a trigger of its own with a WHEN of its own, and the insert one of its own, for
-- the comments trigger's reasons. Both ride in one migration: they are triggers of one table, so
-- one transaction holds asks' lock once (20261117025902's precedent).
create trigger asks_refs_one_source_owed_insert after insert on asks
  for each row execute function refs_one_source_owe('ask');
create trigger asks_refs_one_source_owed_update
  after update of question, options, answer, anchor, block_artifact_id, artifact_id, issue_key on asks
  for each row when (old.question is distinct from new.question
                     or old.options is distinct from new.options
                     or old.answer is distinct from new.answer
                     or old.anchor->>'artifact_id' is distinct from new.anchor->>'artifact_id'
                     or old.block_artifact_id is distinct from new.block_artifact_id
                     or old.artifact_id is distinct from new.artifact_id
                     or old.issue_key is distinct from new.issue_key)
  execute function refs_one_source_owe('ask');
