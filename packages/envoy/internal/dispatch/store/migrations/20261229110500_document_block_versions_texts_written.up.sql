-- Version writes and block indexing record when a document's texts became owed or were written.
-- A nullable column without a default rewrites no row; the whole-table pass finds unmarked rows.
lock table public.document_block_versions in access exclusive mode nowait;
alter table document_block_versions add column texts_written_at timestamptz;
create or replace function document_block_versions_owe() returns trigger language plpgsql as $$
begin
  insert into document_block_versions (artifact_id, version, windows_owed_at, texts_written_at)
  values (new.artifact_id, null, now(), now())
  on conflict (artifact_id) do update
    set version = null,
        windows_owed_at = coalesce(document_block_versions.windows_owed_at, excluded.windows_owed_at),
        texts_written_at = now();
  return null;
end;
$$;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (texts_written_at) on public.document_block_versions to dispatch_reader;
  end if;
end $$;
