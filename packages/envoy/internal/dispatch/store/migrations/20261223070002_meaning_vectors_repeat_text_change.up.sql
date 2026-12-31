-- 20261223070002_meaning_vectors_repeat_text_change.up.sql: a change of a document or comment
-- window's text queues its owner for the repeat pass (meaning_vectors_repeat_queue, migration
-- 20261223070001). A text change leaves the window's vector, and so its copy, as it was until the
-- window is embedded again, so no copy trigger fires, while the window stops being current and can
-- stop being a repeat or stop making one. The row's project_key labels the queue row; where it is
-- null the pass reads the owner's project.
--
-- A trigger of its own, so this migration holds SHARE ROW EXCLUSIVE on embeddings alone, for the
-- catalog write, and never while it waits for meaning_vectors, which every vector write locks after
-- embeddings.
set local lock_timeout = '500ms';

create function public.meaning_vectors_queue_text_change() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.meaning_vectors_repeat_queue (project_key, kind, owner_id)
  values (new.project_key, new.kind,
          case when new.kind = 'comment_block' then split_part(split_part(new.id, '#', 1), '/', 2)
               else split_part(new.id, '#', 1) end);
  return null;
end;
$$;
revoke all on function public.meaning_vectors_queue_text_change() from public;

create trigger meaning_vectors_repeat_text_change after update of content_hash on public.embeddings
  for each row when (new.kind in ('document_block', 'comment_block') and old.content_hash is distinct from new.content_hash)
  execute function public.meaning_vectors_queue_text_change();
