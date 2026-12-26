-- Pull requests link their repository's owner to their attributed issue, and their live children
-- copy that target. Stored rows stay nullable until the committed key fill reaches them.
alter table public.pull_request_attribution_moves add column project_key text, add column owner text, add column parties text[], add column target_project_keys text[];
alter table public.pull_request_event_window_checks add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.pull_request_former_heads add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.pull_request_heads add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.pull_request_link_reads add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.pull_request_reads_owed add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.pull_request_reviews add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.pull_request_window_checks add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.pull_request_window_facts add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.pull_request_window_files add column project_key text, add column owner text, add column parties text[], add column target_project_key text;

create or replace function public.pull_request_window_checks_version() returns trigger language plpgsql as $$
begin
    if tg_op <> 'UPDATE' or
        (to_jsonb(old) - array['project_key', 'owner', 'parties', 'target_project_key']) is distinct from
        (to_jsonb(new) - array['project_key', 'owner', 'parties', 'target_project_key']) then
        new.version = nextval('pull_request_window_checks_versions');
    end if;
    return new;
end;
$$;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (project_key, owner, parties, target_project_keys) on public.pull_request_attribution_moves to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.pull_request_event_window_checks to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.pull_request_former_heads to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.pull_request_heads to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.pull_request_link_reads to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.pull_request_reads_owed to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.pull_request_reviews to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.pull_request_window_checks to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.pull_request_window_facts to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.pull_request_window_files to dispatch_reader;
    end if;
end
$$;
