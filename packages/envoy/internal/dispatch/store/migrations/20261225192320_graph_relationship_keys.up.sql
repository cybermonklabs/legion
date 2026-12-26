-- Relationship rows store the ownership of their source and the project protection of each endpoint.

alter table public.graph_nodes
  add column subject_project text,
  add column owner text,
  add column subject_parties text[],
  add column target_project_keys text[],
  add column copied_project_keys text[];
alter table public.graph_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column copied_project_keys text[];
alter table public.refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[];
alter table public.block_refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_key text;
alter table public.ask_block_refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_key text;
alter table public.comment_block_refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_key text;
alter table public.message_block_refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_key text;
alter table public.workflow_nodes
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table public.workflow_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[];
alter table public.priority_nodes
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table public.priority_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[];
alter table public.issue_resolved add column project_key text;

create or replace function public.dispatch_priority_members_for_viewer(p_priorities text[])
returns table (issue_key text, priority_id text, own boolean, inherited boolean)
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with recursive newest as (
    select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
    from public.priority_tuples t
    where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
      and t.to_id = any(p_priorities)
    order by t.from_id, t.to_id, t.seq desc
  ), seed as (
    select n.from_id as key, n.to_id as priority
    from newest n
    join public.priority_nodes live on live.kind = 'priority' and live.id = n.to_id and live.state = 'live'
    where n.asserted
      and (
        live.project_key = any((select public.dispatch_viewer_projects())::text[])
        or (
          live.project_key is null
          and (
            (select public.dispatch_viewer_open())
            or (live.owner is not null and live.parties && (select public.dispatch_viewer_parties())::text[])
          )
        )
      )
  ), spread (key, priority, depth) as (
    select s.key, s.priority, 0 from seed s
    union all
    select c.key, m.priority, m.depth + 1
    from spread m join public.issues c on c.parent_key = m.key
    where m.depth < 32
  )
  select m.key, m.priority, bool_or(m.depth = 0), bool_or(m.depth > 0)
  from spread m join public.issues i on i.key = m.key
  where i.project_key = any(public.dispatch_viewer_projects())
  group by m.key, m.priority
$$;

revoke all on function public.dispatch_priority_members_for_viewer(text[]) from public;
grant execute on function public.dispatch_priority_members_for_viewer(text[]) to dispatch_app;

insert into public.backlink_pending (kind, key) values ('everything', '');
