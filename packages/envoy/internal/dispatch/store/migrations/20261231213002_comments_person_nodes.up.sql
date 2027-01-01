-- 20261231213002_comments_person_nodes.up.sql: the triggers on comments that keep the project and the
-- time of person_nodes (20261231213000).
--
-- No route changes a comment's address, issue, document or time, and none deletes its row. The
-- triggers name those columns and run only where one changes, so every other write of a comment pays
-- nothing for them. An insert needs none: the tie that lists the comment is written after it.
--
-- A repair by hand that moves or deletes a comment, or moves its document to another project, can
-- leave the row and its count at the old project or hour in two cases: while a save gives the comment
-- its first tie to a person, as neither sees what the other has not committed, and after
-- 20261231213001 where this migration or the next is not applied yet. Nothing puts them right later:
-- a page leaves out a comment that no longer stands on an issue or a project's document, and the
-- total still counts it. Once the repair and every save beside it have committed, run this for the
-- comments that it touched:
--
--   select person_nodes_bring(array_agg(login), array_agg(kind), array_agg(id), array_agg(null::text))
--   from person_nodes where kind = 'comment' and id = any('{<comment ids>}')
--
-- Locks: SHARE ROW EXCLUSIVE on comments alone, for this short transaction.
create function public.person_nodes_note_comment() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.person_node_notes (kind, id) values ('comment', old.id::text);
  if tg_op = 'UPDATE' and new.id <> old.id then
    insert into public.person_node_notes (kind, id) values ('comment', new.id::text);
  end if;
  return null;
end;
$$;

revoke execute on function public.person_nodes_note_comment() from public;

create constraint trigger person_nodes_note_comment_updated
  after update of id, issue_key, artifact_id, created_at on public.comments
  deferrable initially deferred
  for each row
  when ((old.id, old.issue_key, old.artifact_id, old.created_at)
    is distinct from (new.id, new.issue_key, new.artifact_id, new.created_at))
  execute function public.person_nodes_note_comment();

create constraint trigger person_nodes_note_comment_deleted
  after delete on public.comments
  deferrable initially deferred
  for each row
  execute function public.person_nodes_note_comment();
