-- The function runs as its owner, past the policy on priority_nodes, so it asks that policy's rule of each strategic
-- priority that it would name. A priority it withholds leaves ids, inherited and origins. A limited member reads 0 as
-- the revision, since the real one would hint at priorities that it does not see.
set local lock_timeout = '500ms';
create or replace function public.dispatch_issue_inherited_values(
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
             (select public.dispatch_viewer_projects()) as projects,
             (select public.dispatch_viewer_open()) as unlimited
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
      cross join settings s
      where n.kind = 'priority' and n.state = 'live'
        and (not s.request or (("n"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "n"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("n"."project_key" is null and (((select public.dispatch_viewer_open())) or ("n"."owner" is not null and "n"."parties" && ((select public.dispatch_viewer_parties()))::text[])))))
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
           a.own_ids, case when not s.request or s.unlimited then a.own_revision else 0 end, a.inh_ids,
           array(select u.id from unnest(a.own_ids) as u(id) where not (u.id = any(a.inh_ids)) order by u.id collate "C")
    from visible v
    cross join settings s
    join advances a on a.start = v.key
    left join resolved r on r.start = v.key;
  else
    return query
    with settings as materialized (
      select (select public.dispatch_request_role()) as request,
             (select public.dispatch_viewer_projects()) as projects,
             (select public.dispatch_viewer_open()) as unlimited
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
      left join public.priority_nodes n on n.kind = 'priority' and n.id = stated.id
      cross join settings s
      where stated.state = 'live'
        and (not s.request or (("n"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "n"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("n"."project_key" is null and (((select public.dispatch_viewer_open())) or ("n"."owner" is not null and "n"."parties" && ((select public.dispatch_viewer_parties()))::text[])))))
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
           a.own_ids, case when not s.request or s.unlimited then a.own_revision else 0 end, a.inh_ids,
           array(select u.id from unnest(a.own_ids) as u(id) where not (u.id = any(a.inh_ids)) order by u.id collate "C")
    from visible v
    cross join settings s
    join advances a on a.start = v.key
    left join resolved r on r.start = v.key;
  end if;
end;
$$;
