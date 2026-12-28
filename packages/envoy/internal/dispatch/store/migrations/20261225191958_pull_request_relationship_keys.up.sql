-- Pull-request records retain nullable target keys without assigning repository ownership.
alter table public.pull_request_attribution_moves add column target_project_keys text[];
alter table public.pull_request_event_window_checks add column target_project_key text;
alter table public.pull_request_former_heads add column target_project_key text;
alter table public.pull_request_heads add column target_project_key text;
alter table public.pull_request_link_reads add column target_project_key text;
alter table public.pull_request_reads_owed add column target_project_key text;
alter table public.pull_request_reviews add column target_project_key text;
alter table public.pull_request_window_checks add column target_project_key text;
alter table public.pull_request_window_facts add column target_project_key text;
alter table public.pull_request_window_files add column target_project_key text;

create or replace trigger pull_request_window_checks_version
    before insert or update of repo, number, head_sha, settlement, failed_checks, unread, updated_at, version on public.pull_request_window_checks
    for each row execute function public.pull_request_window_checks_version();
create or replace trigger pull_request_event_window_checks_version
    before insert or update of repo, number, head_sha, settlement, failed_checks, unread, updated_at, version on public.pull_request_event_window_checks
    for each row execute function public.pull_request_window_checks_version();

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (target_project_keys) on public.pull_request_attribution_moves to dispatch_reader;
        grant select (target_project_key) on public.pull_request_event_window_checks to dispatch_reader;
        grant select (target_project_key) on public.pull_request_former_heads to dispatch_reader;
        grant select (target_project_key) on public.pull_request_heads to dispatch_reader;
        grant select (target_project_key) on public.pull_request_link_reads to dispatch_reader;
        grant select (target_project_key) on public.pull_request_reads_owed to dispatch_reader;
        grant select (target_project_key) on public.pull_request_reviews to dispatch_reader;
        grant select (target_project_key) on public.pull_request_window_checks to dispatch_reader;
        grant select (target_project_key) on public.pull_request_window_facts to dispatch_reader;
        grant select (target_project_key) on public.pull_request_window_files to dispatch_reader;
    end if;
end
$$;
