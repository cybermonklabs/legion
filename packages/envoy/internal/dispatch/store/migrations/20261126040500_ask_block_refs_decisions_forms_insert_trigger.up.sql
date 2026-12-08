-- replaces: 20261126040500_ask_block_refs_decisions_forms_insert_trigger.up.sql sha256:e8f509744c266ab2517bb3049eaee90d23dc5917a7c92e21f1962711c9d1fc6e
-- 20261126040500_ask_block_refs_decisions_forms_insert_trigger.up.sql
-- Every insert into ask_block_refs of an edge to the retired decisions document owes
-- refs_decisions_forms_owed (20261126040000) the ask whose part holds it, as 20261126040300 owes
-- each comment, for that migration's reasons. An ask's own refs row holds the links of its
-- question alone (refs.AskParts): a link in an option or in the answer is in ask_block_refs and
-- nowhere else, so the release before this one, which reads the Decisions page's link as the
-- issue's retired document, leaves no other trace of it there.
-- A statement trigger over the inserted rows, whose insert keeps an owed row's enqueued_at, and the
-- owner exists, since ask_block_refs.ask_id references it (20261126040200's rules).
-- Its own migration, so the transaction holds ask_block_refs' lock alone (20261117025910's
-- precedent).
--
-- Migrations `20261126040200_block_refs_decisions_forms_insert_trigger`,
-- `20261126040300_comment_block_refs_decisions_forms_insert_trigger`,
-- `20261126040400_message_block_refs_decisions_forms_insert_trigger` and
-- `20261126040500_ask_block_refs_decisions_forms_insert_trigger` use statement triggers over
-- inserted block edges to owe the owner when the target names the former decisions document.
-- The release before can re-index a text and delete nothing:
-- a block that names the issue as a bare key beside the Decisions page's link keeps the issue's
-- edge, which the bare key still finds, and that release only adds the retired document's edge, to
-- the block and to the text's own references.
-- Nothing is deleted for the triggers of `20261117025906`-`20261117025910` to see, and its settle
-- of a row it does not hold relays nothing, so the retired document's edge is the one trace,
-- though the block now holds an edge this release's index of the same text does not write.
-- Only the four block tables are watched, since that release writes a source's own references
-- alone only in `rebuild-refs` and for a document version with no rendering, each of which leaves
-- the source owed a block index, and its block index then inserts the edge into the block table; a
-- link in an ask's option or answer is in `ask_block_refs` and nowhere else.
-- An explicit link to the retired document writes the same edge in this build: a write of this
-- release that indexes the source's whole text clears the row, and a re-index that does not leaves
-- it for one pass of the drain.
-- Each holds its table's lock alone for its short transaction and touches no row; each census
-- answers `0`.

create or replace function refs_decisions_forms_owe_inserted_ask_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_decisions_forms_owed (kind, id)
  select distinct 'ask', fresh.ask_id from fresh
  -- kept for one release: decisions-ref-repair
  where fresh.to_kind = 'artifact' and fresh.to_id like '%/decisions-md'
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger ask_block_refs_decisions_forms_owed_insert after insert on ask_block_refs
  referencing new table as fresh
  for each statement execute function refs_decisions_forms_owe_inserted_ask_block_refs();
