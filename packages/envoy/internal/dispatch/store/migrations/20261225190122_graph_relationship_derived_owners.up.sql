-- Derived issue values and priority membership read their complete source trees when a request changes a visible row.
-- Kept-count viewer checks enforce current viewer grants.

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
      where not (p.key = any(public.dispatch_viewer_projects()))
    )
$$;

revoke all on function public.dispatch_viewer_sees_every_project() from public;
grant execute on function public.dispatch_viewer_sees_every_project() to dispatch_app;

create or replace function public.dispatch_graph_node_recorded(p_kind text, p_id text) returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (select 1 from public.graph_nodes n where n.kind = p_kind and n.id = p_id)
$$;

revoke all on function public.dispatch_graph_node_recorded(text, text) from public;
grant execute on function public.dispatch_graph_node_recorded(text, text) to dispatch_app;
