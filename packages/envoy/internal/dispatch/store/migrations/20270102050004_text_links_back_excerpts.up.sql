-- 20270102050004_text_links_back_excerpts.up.sql — each new version of a document owes the release before its passages.
--
-- The release before keeps the passage beside each mention of a document in refs, and cuts it again at each save. This
-- release reads the passage from the block and writes none. An edit that changes the words and no link leaves refs
-- untouched, so nothing there would tell the release before that its passage is old. The row in
-- reference_excerpt_owed does, and the release before takes it in its own pass. A save of the release before settles
-- the row itself.
--
-- A rollback is an image rollback.
set local lock_timeout = '500ms';

create function public.text_links_back_excerpts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.reference_excerpt_owed as owed (artifact_id, version) values (new.artifact_id, new.number)
  on conflict (artifact_id) do update set version = excluded.version where owed.version < excluded.version;
  perform pg_notify('dispatch_excerpts_owed', '');
  return null;
end;
$$;

revoke execute on function public.text_links_back_excerpts() from public;

create trigger text_links_back_excerpts after insert on public.artifact_versions
  for each row execute function public.text_links_back_excerpts();
