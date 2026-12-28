-- The projects that the pull requests of a row of pull_request_event_window_checks claim, and the protection copied from them.
-- A write of the new columns alone does not advance the version of a check.
set local lock_timeout = '3s';
alter table public.pull_request_event_window_checks
  add column target_project_keys text[],
  add column target_owner_required boolean,
  add column target_parties text[],
  add column copied_project_keys text[],
  add column copied_owner_required boolean,
  add column copied_parties text[];

create or replace trigger pull_request_event_window_checks_version
    before insert or update of repo, number, head_sha, settlement, failed_checks, unread, updated_at, version on public.pull_request_event_window_checks
    for each row execute function public.pull_request_window_checks_version();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_event_window_checks to dispatch_reader;
  end if;
end
$$;
