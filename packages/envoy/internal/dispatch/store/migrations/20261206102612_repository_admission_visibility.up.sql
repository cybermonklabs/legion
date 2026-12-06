-- Admissions only narrow the repository rule. An admission is not a grant:
-- visible issues/defaults remain the only way to read an admitted name.
-- This changes functions and policies in the catalog and rewrites no rows.
create function public.dispatch_viewer_admitted() returns boolean
language sql stable parallel safe as $$
    select coalesce(nullif(current_setting('dispatch.viewer_admitted', true), '')::boolean, true)
$$;

create or replace function public.dispatch_repo_visible(repo text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
    select coalesce($1 is not null and (
        (public.dispatch_viewer_open() and not public.dispatch_viewer_private()
            and not exists (select 1 from public.project_repository_admissions a where a.repository = lower($1)))
        or exists (
            select 1 from public.projects seen
            where (seen.key = any(public.dispatch_viewer_sees())
                    or (public.dispatch_viewer_open() and seen.visibility = 'public'))
                and (seen.default_repo = lower($1) or exists (
                    select 1 from public.issues resolved
                    where resolved.repo = lower($1) and resolved.project_key = seen.key)))
        or (public.dispatch_viewer_open()
            and not exists (select 1 from public.project_repository_admissions a where a.repository = lower($1))
            and not exists (select 1 from public.issues resolved where resolved.repo = lower($1))
            and not exists (
                with recursive chain as (
                    select i.key as start, i.parent_key, i.repo, i.project_key, 0 as depth
                    from public.issues i join public.projects defaulting
                        on defaulting.key = i.project_key and defaulting.default_repo = lower($1)
                    union all
                    select c.start, p.parent_key, p.repo, c.project_key, c.depth + 1
                    from chain c join public.issues p on p.key = c.parent_key and p.project_key = c.project_key
                    where c.repo is null and c.depth < 32)
                select 1 from chain c group by c.start having bool_and(c.repo is null)))), false)
$$;

create or replace function public.dispatch_caller_reads_every_row() returns boolean
language sql stable parallel safe as $$
    select current_setting('role', true) is distinct from 'dispatch_app'
        or (public.dispatch_viewer_open() and not public.dispatch_viewer_private() and not public.dispatch_viewer_admitted())
$$;

-- Preserve each existing policy's complete slow path, command and role set.
-- The catalog inventory includes R-repo and policies of other classes that call
-- one of the three repository rules, including pull_request_heads.
do $$
declare
    p record;
    q text;
    c text;
begin
    for p in select * from pg_policies where schemaname = 'public'
        and (tablename = any(array[
            'delivery_pull_requests','delivery_runs','delivery_run_jobs','delivery_run_warnings',
            'delivery_changes','branch_commits','commit_holds','deploys','merge_window_merge_groups',
            'merge_window_repositories','pull_request_reviews','pull_request_window_checks',
            'pull_request_window_facts','commit_pull_reads','pull_request_texts',
            'pull_request_reads_owed','pull_request_attribution_moves','pull_request_link_reads'])
            or qual ~ 'dispatch_(repo|issue_or_repo|pull_request)_visible'
            or with_check ~ 'dispatch_(repo|issue_or_repo|pull_request)_visible')
    loop
        q := replace(p.qual, 'NOT dispatch_viewer_private()', 'NOT dispatch_viewer_private() AND NOT dispatch_viewer_admitted()');
        c := replace(p.with_check, 'NOT dispatch_viewer_private()', 'NOT dispatch_viewer_private() AND NOT dispatch_viewer_admitted()');
        if (p.qual is not null and q = p.qual) or (p.with_check is not null and c = p.with_check) then
            raise exception 'repository policy %.% has no recognized fast arm', p.tablename, p.policyname;
        end if;
        execute format('alter policy %I on public.%I%s%s', p.policyname, p.tablename,
            case when q is not null then format(' using (%s)', q) else '' end,
            case when c is not null then format(' with check (%s)', c) else '' end);
    end loop;
end
$$;
