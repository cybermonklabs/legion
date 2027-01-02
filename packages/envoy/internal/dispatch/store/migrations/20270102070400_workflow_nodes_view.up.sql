-- 20270102070400_workflow_nodes_view.up.sql — workflow_nodes becomes a view of graph_nodes.
--
-- The same as 20270102070200_priority_nodes_view, for the steps, the plans, the milestones and the three
-- kinds of attestation. Eight columns of the old table are not in graph_nodes, and the view gives each as a
-- constant of its type, because builds read them by name. Seven of them are keys that the database computes
-- from other columns. The eighth, plan_cancellation_answers, held answers that now have a table of their own,
-- so the file stops if a row holds an answer that the table does not hold.
--
-- The functions of the triggers that wait on graph_nodes
-- (20270101054800_graph_nodes_work_record_triggers) get their bodies here. They keep the order of the
-- steps and the merge windows right from graph_nodes, as the triggers of the old table did.
--
-- The comparison of the two tables runs once before the lock too, and that result is not used: it brings the
-- pages into memory, so no write waits for the disk while the second run, behind the lock, decides.
set local lock_timeout = '500ms';
do $$ begin
  perform count(*) filter (where (o.supertag, o.visibility, o.state, o.attributes, o.made_at, o.made_by, o.source_event) is distinct from
    (g.supertag, g.visibility, g.state, g.attributes, g.made_at, g.made_by, g.source_event)),
    count(*) filter (where o.plan_cancellation_answers <> '{}' and exists (
      select from jsonb_each(o.plan_cancellation_answers) saved(version, write)
      where not exists (select from public.workflow_plan_cancellation_answers a
        where a.plan_kind = o.kind and a.plan_id = o.id and a.plan_version::text = saved.version
          and a.request_body = saved.write->'body' and a.answer = saved.write->'record')))
  from public.workflow_nodes o full join (select * from public.graph_nodes where kind in ('step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation')) g on g.kind = o.kind and g.id = o.id;
end $$;
lock table public.workflow_nodes in access exclusive mode;

do $$ begin
  if exists (select from public.workflow_nodes) and not exists (
      select from public.table_copies where copy = 'graph_stores' and proved_at is not null) then
    raise exception 'workflow_nodes holds rows that the graph is not proved to hold'
      using hint = 'First run a release that has 20270101055100_graph_store_copy and not this migration, until its job has stored proved_at in table_copies.';
  end if;
end $$;

insert into public.key_fills (table_name, done_at) values ('workflow_nodes', now())
on conflict (table_name) do update set done_at = coalesce(key_fills.done_at, excluded.done_at);
do $$ declare differ bigint; unsaved bigint; begin
  select count(*) filter (where (o.supertag, o.visibility, o.state, o.attributes, o.made_at, o.made_by, o.source_event) is distinct from
    (g.supertag, g.visibility, g.state, g.attributes, g.made_at, g.made_by, g.source_event)),
    count(*) filter (where o.plan_cancellation_answers <> '{}' and exists (
      select from jsonb_each(o.plan_cancellation_answers) saved(version, write)
      where not exists (select from public.workflow_plan_cancellation_answers a
        where a.plan_kind = o.kind and a.plan_id = o.id and a.plan_version::text = saved.version
          and a.request_body = saved.write->'body' and a.answer = saved.write->'record')))
  into differ, unsaved
  from public.workflow_nodes o full join (select * from public.graph_nodes where kind in ('step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation')) g on g.kind = o.kind and g.id = o.id;
  if differ <> 0 then
    raise exception '% nodes of workflow_nodes differ from the graph', differ;
  end if;
  if unsaved <> 0 then
    raise exception '% plans hold an answer in workflow_nodes.plan_cancellation_answers that workflow_plan_cancellation_answers does not hold', unsaved
      using hint = 'Store each answer in workflow_plan_cancellation_answers as the column holds it, with its plan, version, request and events, and run the migrations again.';
  end if;
end $$;

-- legion-envoy-v106.0.0 reads and writes workflow_nodes, and the view of this name keeps both.
-- squawk-ignore ban-drop-table
drop table public.workflow_nodes;
create view workflow_nodes with (security_invoker = true) as
  select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event,
    '{}'::jsonb as plan_cancellation_answers, subject_project as project_key, owner, subject_parties as parties,
    null::text as writer_project, null::text as writer_person, null::boolean as writer_recorded, null::boolean as writer_decides,
    null::boolean as writer_project_known, null::text as writer_origin, null::text as recipient_project
  from graph_nodes where coalesce(kind in ('step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation'), false);
alter view workflow_nodes alter column attributes set default '{}'::jsonb;
do $$ begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, plan_cancellation_answers, project_key, owner, parties,
      writer_project, writer_person, writer_recorded, writer_decides, writer_project_known, writer_origin, recipient_project) on workflow_nodes to dispatch_reader;
  end if;
end $$;

CREATE OR REPLACE FUNCTION public.graph_step_node()
 RETURNS trigger
 LANGUAGE plpgsql
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
begin
  if tg_op = 'DELETE' then
    perform public.workflow_sync_step(old.id);
  else
    if tg_op = 'UPDATE' and old.kind = 'step' and (old.kind, old.id) <> (new.kind, new.id) then
      perform public.workflow_sync_step(old.id);
    end if;
    if new.kind = 'step' then
      perform public.workflow_sync_step(new.id);
    end if;
  end if;
  return null;
end
$function$;

CREATE OR REPLACE FUNCTION public.graph_merge_window_rows()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
    issue text := new.attributes ->> 'issue';
    owed text[] := '{}';
begin
    if new.kind = 'plan' then
        owed := array_append(check_states_owe_ci_attesters(array[issue]), issue);
    elsif new.kind = 'step' then
        if (old.attributes -> 'generation', old.attributes -> 'task', old.attributes -> 'step',
            old.attributes -> 'kind', old.attributes -> 'role', old.attributes -> 'type',
            old.attributes -> 'started_at', old.attributes -> 'ended_at', old.attributes -> 'agent',
            old.attributes -> 'session', old.attributes -> 'repo', old.attributes -> 'pull_request')
           is distinct from
           (new.attributes -> 'generation', new.attributes -> 'task', new.attributes -> 'step',
            new.attributes -> 'kind', new.attributes -> 'role', new.attributes -> 'type',
            new.attributes -> 'started_at', new.attributes -> 'ended_at', new.attributes -> 'agent',
            new.attributes -> 'session', new.attributes -> 'repo', new.attributes -> 'pull_request') then
            owed := check_states_owe_ci_attesters(array[issue]);
        end if;
        if new.attributes ->> 'role' = 'acceptance' or
           old.attributes ->> 'pull_request' is null and new.attributes ->> 'pull_request' is not null then
            owed := array_append(owed, issue);
        end if;
    end if;
    if cardinality(owed) > 0 then
        perform merge_window_dispatch_rows(owed, 'result', new.id, clock_timestamp());
    end if;
    return null;
end $function$;

CREATE OR REPLACE FUNCTION public.qualified_need_reader_floor()
 RETURNS trigger
 LANGUAGE plpgsql
 SET lock_timeout TO '5s'
AS $function$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);
  if exists (
    select
    from public.graph_nodes node
    cross join lateral pg_catalog.jsonb_array_elements(
      case when pg_catalog.jsonb_typeof(node.attributes -> 'tasks') = 'array'
        then node.attributes -> 'tasks' else '[]'::pg_catalog.jsonb end) as task (body)
    cross join lateral pg_catalog.jsonb_array_elements(
      case when pg_catalog.jsonb_typeof(task.body -> 'qualified_needs') = 'array'
        then task.body -> 'qualified_needs' else '[]'::pg_catalog.jsonb end) as need (body)
    where node.kind = 'plan'
      and (need.body ->> 'issue') is distinct from (node.attributes ->> 'issue')
  ) then
    raise exception using
      errcode = 'check_violation',
      message = pg_catalog.format('%s refuses a process at block schema %s, below the qualified-need floor 25: a stored plan needs work of another issue, which a build below block schema 25 does not read; use a build at block schema 25 or later (the qualified-need floor in docs/site/src/content/docs/dispatch/server/processes.md)', tg_table_name, new.schema_version);
  end if;
  return new;
end $function$;

CREATE OR REPLACE FUNCTION public.unfilled_step_writer_projects(p_id text)
 RETURNS text[]
 LANGUAGE sql
 STABLE
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
  select public.workflow_step_writer_projects(made_by)
  from public.graph_nodes where kind = 'step' and id = p_id
$function$;

-- legion-envoy-v106.0.0 names these functions in the triggers of the dropped table alone.
-- squawk-ignore ban-drop-function
drop function public.workflow_sync_step_node(), public.merge_window_workflow_rows();
