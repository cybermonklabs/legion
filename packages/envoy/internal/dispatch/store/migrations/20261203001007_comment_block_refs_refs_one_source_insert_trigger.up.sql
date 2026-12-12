-- 20261203001007_comment_block_refs_refs_one_source_insert_trigger.up.sql
-- Every insert into comment_block_refs owes refs_one_source_owed (20261203001000) each comment
-- whose block edges it wrote, as 20261203001006 owes each document an insert into block_refs
-- touches, for that migration's reasons: a build that predates the one-source rule re-indexes a
-- comment's blocks with the rule it knows - its block-index pass of a comment left owed one, its
-- drain of a `scope` row - and writes back the block edge of a key the comment wrote in code,
-- and where the comment names the same target in prose no refs row comes with it. This build
-- re-indexes a comment's blocks only beside its references and settles the row after both
-- (refs.replaceRefs, after refs.IndexItem), so only an insert by a build that does not settle
-- this table stays owed.
-- A statement trigger over the inserted rows, whose insert keeps an owed row's enqueued_at, a
-- row written for a comment that is gone owes nothing, and the rows are made distinct before
-- that probe (20261203001006's rules).
-- Its own migration, so the transaction holds comment_block_refs' lock alone (20261117025908's
-- precedent).
create or replace function refs_one_source_owe_added_comment_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_one_source_owed (kind, id)
  select 'comment', owed.comment_id from (select distinct comment_id from added) as owed
  where exists (select 1 from comments c where c.id = owed.comment_id)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger comment_block_refs_refs_one_source_owed_insert after insert on comment_block_refs
  referencing new table as added
  for each statement execute function refs_one_source_owe_added_comment_block_refs();
