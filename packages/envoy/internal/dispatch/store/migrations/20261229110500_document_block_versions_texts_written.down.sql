-- Restore the version marker before removing its timestamp. Run in one transaction.
lock table public.document_block_versions in access exclusive mode nowait;
create or replace function document_block_versions_owe() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into document_block_versions (artifact_id, version, windows_owed_at)
  values (new.artifact_id, null, now())
  on conflict (artifact_id) do update
    set version = null,
        windows_owed_at = coalesce(document_block_versions.windows_owed_at, excluded.windows_owed_at);
  insert into artifact_version_pass_owed (artifact_id, owed_at, claimed_until)
  values (new.artifact_id, clock_timestamp(), null)
  on conflict (artifact_id) do update
    set owed_at = excluded.owed_at,
        claimed_until = null;
  return null;
end;
$$;
alter table public.document_block_versions drop column texts_written_at;
delete from public.schema_migrations where version = 20261229110500;
