-- The projects that the pull requests of a row of merge_bot_pull_request_claims claim, and the protection copied from them.
set local lock_timeout = '3s';
alter table public.merge_bot_pull_request_claims
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.merge_bot_pull_request_claims to dispatch_reader;
  end if;
end
$$;
