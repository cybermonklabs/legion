-- The build before shows the passage it stored beside a document's link (refs.excerpt_text). This build stores no
-- passage, so each new version of a document that has links owes the build before its passages: that build then
-- shows none until it has cut them again. Its own save settles the row in the same transaction.
create function public.artifact_versions_owe_excerpts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.reference_excerpt_owed as o (artifact_id, version)
  select n.artifact_id, max(n.number) from new_rows n
  where exists (select from public.refs r where r.from_kind = 'artifact' and r.from_id = n.artifact_id::text)
  group by n.artifact_id
  on conflict (artifact_id) do update set version = excluded.version where o.version < excluded.version;
  if found then
    perform pg_notify('dispatch_excerpts_owed', '');
  end if;
  return null;
end $$;

revoke all on function public.artifact_versions_owe_excerpts() from public;

set local lock_timeout = '3s';

create trigger artifact_versions_owe_excerpts after insert on public.artifact_versions
  referencing new table as new_rows for each statement execute function public.artifact_versions_owe_excerpts();
