-- Raw inheritance stays owner-only; request SQL receives resolved priority and advances for readable subjects.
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
language plpgsql stable parallel safe security definer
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
          or i.project_key in (select unnest((select public.dispatch_viewer_projects())))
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
          or i.project_key in (select unnest((select public.dispatch_viewer_projects())))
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
revoke execute on function public.dispatch_issue_inheritance(text[], timestamptz) from dispatch_app;

create function public.dispatch_issue_inherited_values(
  subjects text[],
  at_cut timestamptz default null
) returns table (
  issue_key text,
  priority smallint,
  priority_source text,
  ids text[],
  revision bigint,
  inherited text[],
  origins text[]
)
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if at_cut is null then
    return query
    with settings as materialized (
      select (select public.dispatch_request_role()) as request,
             (select public.dispatch_viewer_projects()) as projects
    ), visible as materialized (
      select i.key
      from public.issues i cross join settings s
      where i.key = any(subjects) and (not s.request or i.project_key = any(s.projects))
    ), chain as materialized (
      select c.*
      from public.dispatch_issue_inheritance(array(select v.key from visible v), null) c
    ), resolved as (
      select distinct on (c.start) c.start, c.key, c.project_key, c.priority as prio, c.depth
      from chain c
      where c.priority is not null
      order by c.start, c.depth
    ), current_advances as materialized (
      select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.seq, t.asserted
      from public.priority_tuples t
      where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
        and t.from_id in (select c.key from chain c)
      order by t.from_id, t.to_id, t.seq desc
    ), live as materialized (
      select n.id collate "C" as id
      from public.priority_nodes n
      where n.kind = 'priority' and n.state = 'live'
    ), advances as (
      select c.start,
             coalesce(array_agg(distinct a.to_id collate "C" order by a.to_id collate "C")
               filter (where a.asserted and l.id is not null and c.depth = 0), '{}') as own_ids,
             coalesce(max(a.seq) filter (where c.depth = 0), 0) as own_revision,
             coalesce(array_agg(distinct a.to_id collate "C" order by a.to_id collate "C")
               filter (where a.asserted and l.id is not null and c.depth > 0), '{}') as inh_ids
      from chain c
      left join current_advances a on a.from_id = c.key
      left join live l on l.id = a.to_id collate "C"
      group by c.start
    )
    select v.key, r.prio,
           case when r.depth > 0 and (not s.request or r.project_key = any(s.projects)) then r.key end,
           a.own_ids, a.own_revision, a.inh_ids,
           array(select u.id from unnest(a.own_ids) as u(id) where not (u.id = any(a.inh_ids)) order by u.id collate "C")
    from visible v
    cross join settings s
    join advances a on a.start = v.key
    left join resolved r on r.start = v.key;
  else
    return query
    with settings as materialized (
      select (select public.dispatch_request_role()) as request,
             (select public.dispatch_viewer_projects()) as projects
    ), visible as materialized (
      select i.key
      from public.issues i cross join settings s
      where i.key = any(subjects) and (not s.request or i.project_key = any(s.projects))
    ), chain as materialized (
      select c.*
      from public.dispatch_issue_inheritance(array(select v.key from visible v), at_cut) c
    ), resolved as (
      select distinct on (c.start) c.start, c.key, c.project_key, c.priority as prio, c.depth
      from chain c
      where c.priority is not null
      order by c.start, c.depth
    ), current_advances as materialized (
      select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.seq, t.asserted
      from public.priority_tuples t
      where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
        and t.from_id in (select c.key from chain c)
        and t.at <= at_cut
      order by t.from_id, t.to_id, t.seq desc
    ), live as materialized (
      select stated.id collate "C" as id
      from (
        select distinct on (t.from_id) t.from_id as id, t.to_id as state
        from public.priority_tuples t
        where t.from_kind = 'priority' and t.kind = 'state'
          and t.to_kind = 'value' and t.at <= at_cut
        order by t.from_id, t.seq desc
      ) stated
      where stated.state = 'live'
    ), advances as (
      select c.start,
             coalesce(array_agg(distinct a.to_id collate "C" order by a.to_id collate "C")
               filter (where a.asserted and l.id is not null and c.depth = 0), '{}') as own_ids,
             coalesce(max(a.seq) filter (where c.depth = 0), 0) as own_revision,
             coalesce(array_agg(distinct a.to_id collate "C" order by a.to_id collate "C")
               filter (where a.asserted and l.id is not null and c.depth > 0), '{}') as inh_ids
      from chain c
      left join current_advances a on a.from_id = c.key
      left join live l on l.id = a.to_id collate "C"
      group by c.start
    )
    select v.key, r.prio,
           case when r.depth > 0 and (not s.request or r.project_key = any(s.projects)) then r.key end,
           a.own_ids, a.own_revision, a.inh_ids,
           array(select u.id from unnest(a.own_ids) as u(id) where not (u.id = any(a.inh_ids)) order by u.id collate "C")
    from visible v
    cross join settings s
    join advances a on a.start = v.key
    left join resolved r on r.start = v.key;
  end if;
end;
$$;

revoke execute on function public.dispatch_issue_inherited_values(text[], timestamptz) from public;
grant execute on function public.dispatch_issue_inherited_values(text[], timestamptz) to dispatch_app;
