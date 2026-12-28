-- Derived issue values and priority membership read their complete source trees when a request changes a visible row.
-- Historical inherited priorities and kept-count viewer checks enforce current viewer grants without exposing hidden source keys.
set local lock_timeout = '3s';

alter function public.issue_resolved_recompute(text[], boolean) security definer;
alter function public.issue_resolved_recompute(text[], boolean) set search_path = pg_catalog, public, pg_temp;
alter function public.issues_issue_resolved() security definer;
alter function public.issues_issue_resolved() set search_path = pg_catalog, public, pg_temp;
alter function public.issue_components_issue_resolved() security definer;
alter function public.issue_components_issue_resolved() set search_path = pg_catalog, public, pg_temp;

alter function public.priority_members_recompute(text[], text, boolean) security definer;
alter function public.priority_members_recompute(text[], text, boolean) set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_recompute() security definer;
alter function public.issues_priority_members_recompute() set search_path = pg_catalog, public, pg_temp;
alter function public.priority_tuples_priority_members_recompute() security definer;
alter function public.priority_tuples_priority_members_recompute() set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_fields() security definer;
alter function public.issues_priority_members_fields() set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_pair() security definer;
alter function public.issues_priority_members_pair() set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_rank() security definer;
alter function public.issues_priority_members_rank() set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_delete() security definer;
alter function public.issues_priority_members_delete() set search_path = pg_catalog, public, pg_temp;

revoke all on function public.issue_resolved_recompute(text[], boolean) from public;
revoke all on function public.issues_issue_resolved() from public;
revoke all on function public.issue_components_issue_resolved() from public;
revoke all on function public.priority_members_recompute(text[], text, boolean) from public;
revoke all on function public.issues_priority_members_recompute() from public;
revoke all on function public.priority_tuples_priority_members_recompute() from public;
revoke all on function public.issues_priority_members_fields() from public;
revoke all on function public.issues_priority_members_pair() from public;
revoke all on function public.issues_priority_members_rank() from public;
revoke all on function public.issues_priority_members_delete() from public;

grant execute on function public.issue_resolved_recompute(text[], boolean) to dispatch_app;
grant execute on function public.priority_members_recompute(text[], text, boolean) to dispatch_app;

alter view public.graph_edges set (security_invoker = on);

create or replace function public.dispatch_viewer_sees_every_project() returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select public.dispatch_viewer_open()
    and not exists (
      select 1
      from public.projects p
      where not (p.key = any((select public.dispatch_viewer_projects())::text[]))
    )
$$;

revoke all on function public.dispatch_viewer_sees_every_project() from public;
grant execute on function public.dispatch_viewer_sees_every_project() to dispatch_app;

create or replace function public.dispatch_issue_priorities_at(
  p_keys text[],
  p_cut timestamptz
) returns table (
  issue_key text,
  priority smallint,
  source text
)
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with recursive viewer as (
    select public.dispatch_viewer_projects() as projects
  ),
  walk (start, key, parent_key, project_key, priority, depth) as (
    select i.key, i.key, s.payload->>'parent', i.project_key, (s.payload->>'priority')::smallint, 0
    from public.issues i
    cross join viewer v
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
            and sx.created_at <= p_cut
          order by sx.seq desc
          limit 1
        )
      limit 1
    ) s
    where p_keys is not null
      and cardinality(p_keys) > 0
      and i.key = any(p_keys)
      and i.project_key = any(v.projects)
    union all
    select w.start, p.key, s.payload->>'parent', p.project_key, (s.payload->>'priority')::smallint, w.depth + 1
    from walk w
    join public.issues p on p.key = w.parent_key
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
            and sx.created_at <= p_cut
          order by sx.seq desc
          limit 1
        )
      limit 1
    ) s
    where w.priority is null and w.depth < 32
  )
  select w.start as issue_key,
         max(w.priority)::smallint as priority,
         max(case when w.depth > 0 and w.project_key = any(v.projects) then w.key end) as source
  from walk w
  cross join viewer v
  where w.priority is not null
  group by w.start
$$;

revoke all on function public.dispatch_issue_priorities_at(text[], timestamptz) from public;
grant execute on function public.dispatch_issue_priorities_at(text[], timestamptz) to dispatch_app;

create or replace function public.dispatch_graph_node_recorded(p_kind text, p_id text) returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (select 1 from public.graph_nodes n where n.kind = p_kind and n.id = p_id)
$$;

revoke all on function public.dispatch_graph_node_recorded(text, text) from public;
grant execute on function public.dispatch_graph_node_recorded(text, text) to dispatch_app;
