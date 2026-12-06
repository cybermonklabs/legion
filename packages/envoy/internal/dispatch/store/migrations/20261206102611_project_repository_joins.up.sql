-- Repository membership, immutable admissions and open join proofs. Expand-only:
-- public projects record nothing and the preceding build remains able to serve
-- them. New tables are class P. No existing table is filled or rewritten.
--
-- Deferred triggers take no advisory or row lock: writers take the project owner
-- lock before their rank/issue locks, and issue_resolved may hold
-- priority_members_lock at commit. A missed legacy write is recovered by the
-- membership pass, which verifies GitHub outside every transaction.
set local lock_timeout = '500ms';

create table project_repository_members (
    project_key text not null references projects(key) on delete cascade,
    repository text not null check (repository = lower(repository)),
    primary key (project_key, repository)
);
create table project_repository_admissions (
    project_key text not null references projects(key) on delete cascade,
    repository text not null check (repository = lower(repository)),
    repository_id bigint not null check (repository_id > 0),
    admitted_at timestamptz not null default statement_timestamp(),
    admitted_via text not null check (admitted_via in ('closing','join','rename','recovery')),
    primary key (project_key, repository, repository_id)
);
create index project_repository_admissions_repository on project_repository_admissions(repository);
create table project_repository_joins (
    project_key text not null references projects(key) on delete cascade,
    repository text not null check (repository = lower(repository)),
    repository_id bigint not null check (repository_id > 0),
    requested_at timestamptz not null default statement_timestamp(),
    requested_by text not null,
    primary key (project_key, repository, requested_at),
    unique (project_key, repository, repository_id)
);
create table project_repository_join_confirmations (
    project_key text not null,
    repository text not null,
    requested_at timestamptz not null,
    stopper text not null check (stopper ~ '^[a-z0-9-]+$'),
    count integer not null check (count >= 0),
    confirmed_at timestamptz not null default statement_timestamp(),
    confirmed_by text not null,
    primary key (project_key, repository, requested_at, stopper),
    foreign key (project_key, repository, requested_at)
        references project_repository_joins on delete cascade
);

alter table project_repository_members enable row level security;
create policy viewer on project_repository_members for all to public
    using ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()) or dispatch_sees_project(project_key))
    with check ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()) or dispatch_sees_project(project_key));
alter table project_repository_admissions enable row level security;
create policy viewer on project_repository_admissions for all to public
    using ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()) or dispatch_sees_project(project_key))
    with check ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()) or dispatch_sees_project(project_key));
alter table project_repository_joins enable row level security;
create policy viewer on project_repository_joins for all to public
    using ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()) or dispatch_sees_project(project_key))
    with check ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()) or dispatch_sees_project(project_key));
alter table project_repository_join_confirmations enable row level security;
create policy viewer on project_repository_join_confirmations for all to public
    using ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()) or dispatch_sees_project(project_key))
    with check ((select not dispatch_request_role()) or (select dispatch_viewer_open() and not dispatch_viewer_private()) or dispatch_sees_project(project_key));
grant select, insert, update, delete on project_repository_members, project_repository_admissions,
    project_repository_joins, project_repository_join_confirmations to dispatch_app;

-- Recompute only the names the changed source row could have affected. No id is
-- guessed here: only a verified closing, join, rename or recovery admits one.
create function project_repository_members_apply(p_project text, p_repositories text[])
returns void language plpgsql security definer set search_path = pg_catalog, public as $$
declare
    v_repository text;
begin
    if not exists (select 1 from public.projects p where p.key = p_project
        and (p.closing_since is not null or p.visibility = 'private')) then
        return;
    end if;
    for v_repository in select distinct lower(r) from unnest(p_repositories) r where r is not null loop
        if exists (select 1 from public.projects p where p.key = p_project and lower(p.default_repo) = v_repository)
            or exists (select 1 from public.issues i where i.project_key = p_project and lower(i.repo) = v_repository) then
            if not exists (select 1 from public.project_repository_admissions a
                where a.project_key = p_project and a.repository = v_repository) then
                raise exception 'repository % needs a ready join for project %', v_repository, p_project using errcode = 'RJ409';
            end if;
            insert into public.project_repository_members(project_key, repository)
                values (p_project, v_repository) on conflict do nothing;
        else
            delete from public.project_repository_members where project_key = p_project and repository = v_repository;
        end if;
    end loop;
end
$$;
revoke execute on function project_repository_members_apply(text, text[]) from public;

create function project_repository_members_issue_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
    if tg_op <> 'INSERT' then
        perform public.project_repository_members_apply(old.project_key, array[old.repo]);
    end if;
    if tg_op <> 'DELETE' then
        perform public.project_repository_members_apply(new.project_key, array[new.repo]);
    end if;
    return null;
end
$$;
create constraint trigger project_repository_members_issue_insert
    after insert on issues deferrable initially deferred for each row
    execute function project_repository_members_issue_changed();
create constraint trigger project_repository_members_issue_update
    after update of repo, project_key on issues deferrable initially deferred for each row
    when (old.repo is distinct from new.repo or old.project_key is distinct from new.project_key)
    execute function project_repository_members_issue_changed();
create constraint trigger project_repository_members_issue_delete
    after delete on issues deferrable initially deferred for each row
    execute function project_repository_members_issue_changed();

create function project_repository_members_project_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
    perform public.project_repository_members_apply(new.key,
        array[old.default_repo, new.default_repo] || array(select i.repo from public.issues i where i.project_key = new.key and i.repo is not null));
    return null;
end
$$;
create constraint trigger project_repository_members_project_update
    after update of default_repo, visibility on projects deferrable initially deferred for each row
    when (old.default_repo is distinct from new.default_repo or old.visibility is distinct from new.visibility)
    execute function project_repository_members_project_changed();
