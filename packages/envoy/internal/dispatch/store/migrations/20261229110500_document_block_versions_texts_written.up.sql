-- Version writes and block indexing record when a document's texts became owed or were written.
-- A nullable column without a default rewrites no row; the whole-table pass finds unmarked rows.
-- document_block_versions_owe() also stamps artifact_version_pass_owed, as 20261228150207 left it.
lock table public.document_block_versions in access exclusive mode nowait;
alter table document_block_versions add column texts_written_at timestamptz;
create or replace function document_block_versions_owe() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into document_block_versions (artifact_id, version, windows_owed_at, texts_written_at)
  values (new.artifact_id, null, now(), now())
  on conflict (artifact_id) do update
    set version = null,
        windows_owed_at = coalesce(document_block_versions.windows_owed_at, excluded.windows_owed_at),
        texts_written_at = now();
  insert into artifact_version_pass_owed (artifact_id, owed_at, claimed_until)
  values (new.artifact_id, clock_timestamp(), null)
  on conflict (artifact_id) do update
    set owed_at = excluded.owed_at,
        claimed_until = null;
  return null;
end;
$$;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (texts_written_at) on public.document_block_versions to dispatch_reader;
  end if;
end $$;
