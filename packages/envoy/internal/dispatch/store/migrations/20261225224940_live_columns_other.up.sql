-- The notes of undelivered notices store what they took from their sources.
set local lock_timeout = '3s';
alter table public.outbox_role_undelivered_notes
    add column if not exists project_key text,
    add column if not exists target_project_keys text[],
    add column if not exists target_owner_required boolean,
    add column if not exists target_parties text[],
    add column if not exists copied_project_keys text[],
    add column if not exists copied_owner_required boolean,
    add column if not exists copied_parties text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (project_key, target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.outbox_role_undelivered_notes to dispatch_reader;
  end if;
end
$$;
