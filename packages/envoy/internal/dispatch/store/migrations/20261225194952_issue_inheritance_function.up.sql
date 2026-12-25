-- Visible issues may inherit scalar priority or repository values from hidden ancestors without exposing ancestor titles or bodies.
create function public.dispatch_issue_inheritance(
  subjects text[],
  at_cut timestamptz default null
) returns table (
  start text,
  key text,
  parent_key text,
  project_key text,
  priority smallint,
  repo text,
  depth integer
)
language plpgsql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if at_cut is null then
    return query
    with recursive chain(start_key, issue_key, parent, project, prio, repo_name, depth_n) as (
      select
        i.key,
        i.key,
        i.parent_key,
        i.project_key,
        i.priority,
        i.repo,
        0
      from public.issues i
      where i.key = any(subjects)
        and (
          not (select public.dispatch_request_role())
          or i.project_key = any((select public.dispatch_viewer_projects())::text[])
        )
      union all
      select
        c.start_key,
        p.key,
        p.parent_key,
        p.project_key,
        p.priority,
        p.repo,
        c.depth_n + 1
      from chain c
      join public.issues p on p.key = c.parent
      where c.depth_n < 32
    )
    select c.start_key, c.issue_key, c.parent, c.project, c.prio, c.repo_name, c.depth_n
    from chain c;
  else
    return query
    with recursive chain(start_key, issue_key, parent, project, prio, repo_name, depth_n) as (
      select
        i.key,
        i.key,
        s.payload->>'parent',
        i.project_key,
        (s.payload->>'priority')::smallint,
        s.payload->>'repo',
        0
      from public.issues i
      cross join lateral (
        select e.payload
        from public.events e
        where e.issue_key = i.key
          and e.type in ('issue.created', 'issue.updated', 'issue.closed')
          and e.seq = (
            select sx.seq
            from public.events sx
            where sx.issue_key = i.key
              and sx.type in ('issue.created', 'issue.updated', 'issue.closed')
              and sx.created_at <= at_cut
            order by sx.seq desc
            limit 1
          )
        limit 1
      ) s
      where i.key = any(subjects)
        and (
          not (select public.dispatch_request_role())
          or i.project_key = any((select public.dispatch_viewer_projects())::text[])
        )
      union all
      select
        c.start_key,
        p.key,
        s.payload->>'parent',
        p.project_key,
        (s.payload->>'priority')::smallint,
        s.payload->>'repo',
        c.depth_n + 1
      from chain c
      join public.issues p on p.key = c.parent
      cross join lateral (
        select e.payload
        from public.events e
        where e.issue_key = p.key
          and e.type in ('issue.created', 'issue.updated', 'issue.closed')
          and e.seq = (
            select sx.seq
            from public.events sx
            where sx.issue_key = p.key
              and sx.type in ('issue.created', 'issue.updated', 'issue.closed')
              and sx.created_at <= at_cut
            order by sx.seq desc
            limit 1
          )
        limit 1
      ) s
      where c.depth_n < 32
    )
    select c.start_key, c.issue_key, c.parent, c.project, c.prio, c.repo_name, c.depth_n
    from chain c;
  end if;
end;
$$;

revoke execute on function public.dispatch_issue_inheritance(text[], timestamptz) from public;
grant execute on function public.dispatch_issue_inheritance(text[], timestamptz) to dispatch_app;
