-- Each name that GitHub gave a repository, with the id of the repository. github_repository_observations holds the evidence,
-- and a trigger of the next migration keeps this table by it.
-- A pull request is looked up under every name of its repository, several times for each write of one, and working the names
-- out from the evidence takes longer than the rest of that lookup.
-- It locks pull_request_item_claim_marks alone, which holds the few pull requests that wait for the worker, for milliseconds.
-- An image rollback leaves the tables, the functions and the column in place; no down migration is needed.
set local lock_timeout = '500ms';

create table public.github_repository_names (
    name text not null,
    repository_id bigint not null,
    -- Another repository has the name now.
    former boolean not null default false,
    primary key (name, repository_id)
);
create unique index github_repository_names_now on public.github_repository_names (name) where not former;
create index github_repository_names_repository on public.github_repository_names (repository_id);
alter table only public.github_repository_names enable row level security;
create policy dispatch_row_security on public.github_repository_names to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.github_repository_names using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.github_repository_names from public, dispatch_app, dispatch_row_limited;

-- A link stands for its own address, whoever has the name there. This is what else it stood for when it was stored, and
-- when a name went to another repository: the item of the repository with that id, or the item under that name. So what an
-- issue linked before stays with the first repository, and what one links later does not reach it.
create table public.github_link_targets (
    url text not null,
    number integer not null,
    repository_id bigint not null default 0,
    name text not null default '',
    primary key (url, repository_id, name),
    check ((repository_id = 0) <> (name = ''))
);
create index github_link_targets_repository on public.github_link_targets (repository_id, number) where repository_id <> 0;
create index github_link_targets_name on public.github_link_targets (name, number) where name <> '';
alter table only public.github_link_targets enable row level security;
create policy dispatch_row_security on public.github_link_targets to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.github_link_targets using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.github_link_targets from public, dispatch_app, dispatch_row_limited;

-- What was known of a pull request when a name of its repository went to another one, whose pull request of the same number
-- has other words. Under that name the issues go on claiming, and nothing says that the words there are read. Under another
-- name both hold until it has words of its own.
create table public.pull_request_item_former_claims (
    repo text not null,
    number integer not null,
    issue_keys text[] not null,
    words_read boolean not null,
    primary key (repo, number)
);
alter table only public.pull_request_item_former_claims enable row level security;
create policy dispatch_row_security on public.pull_request_item_former_claims to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.pull_request_item_former_claims using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.pull_request_item_former_claims from public, dispatch_app, dispatch_row_limited;

create function public.repository_names_of(p_repo text) returns setof text
language sql stable parallel safe rows 2 as $$
select regexp_replace(lower(p_repo), '\.git$', '')
union
select other.name
from public.github_repository_names own
join public.github_repository_names other on other.repository_id = own.repository_id and not other.former
where own.name = (select regexp_replace(lower(p_repo), '\.git$', '')) and not own.former -- once, and not for each row
$$;

revoke all on function public.repository_names_of(text) from public, dispatch_app, dispatch_row_limited;

-- A later mark waits until no other one does. A rename leaves one for each pull request of the repository.
alter table public.pull_request_item_claim_marks add column later boolean not null default false;
create index pull_request_item_claim_marks_now on public.pull_request_item_claim_marks (id) where not later;
create index pull_request_item_claim_marks_renamed on public.pull_request_item_claim_marks (repo) where number = 0;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (name, repository_id, former) on public.github_repository_names to dispatch_reader;
        grant select (url, number, repository_id, name) on public.github_link_targets to dispatch_reader;
        grant select (repo, number, issue_keys, words_read) on public.pull_request_item_former_claims to dispatch_reader;
    end if;
end
$$;
