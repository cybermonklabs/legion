-- Read exact counts and first runs from the projection without updating shared aggregate rows.
-- With logical replication, migrate the publisher first. Before migrating a subscriber,
-- wait for it to apply changes through the publisher's migration commit log sequence number.
-- Restore an older data-only dump at its original schema version before applying this migration.

-- A source TRUNCATE takes its own relation lock before its trigger can lock the projection.
lock table public.workflow_nodes, public.workflow_tuples in access share mode nowait;
set local lock_timeout = '500ms';

-- Fence projection writers while old readers can still use all three relations.
lock table public.workflow_step_order in share row exclusive mode nowait;
lock table public.workflow_step_counts, public.workflow_step_groups in access exclusive mode nowait;
lock table public.workflow_step_order in access exclusive mode nowait;

drop trigger workflow_step_order_changed on public.workflow_step_order;

create or replace function public.workflow_truncate_step_order() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  truncate public.workflow_step_order;
  return null;
end
$$;

-- The removed trigger was the function's only caller.
-- squawk-ignore ban-drop-function
drop function public.workflow_step_order_changed();

-- The removed trigger function was the only caller.
-- squawk-ignore ban-drop-function
drop function public.workflow_step_group_changed(text, text, bigint);

-- legion-envoy-v62.0.0 reads this name and the replacement keeps its read contract.
-- squawk-ignore ban-drop-table
drop table public.workflow_step_counts;

-- legion-envoy-v62.0.0 reads this name and the replacement keeps its read contract.
-- squawk-ignore ban-drop-table
drop table public.workflow_step_groups;

create view public.workflow_step_counts with (security_invoker = true) as
select issue, count(*) as runs
from public.workflow_step_order
group by issue;

create view public.workflow_step_groups with (security_invoker = true) as
select totals.issue, totals.task, totals.runs, first_run.generation, first_run.started, first_run.id
from (
  select issue, task, count(*) as runs
  from public.workflow_step_order
  group by issue, task
) totals
cross join lateral (
  select generation, started, id
  from public.workflow_step_order
  where issue = totals.issue and task = totals.task
  order by generation, started, id
  limit 1
) first_run;

grant select (issue, runs) on public.workflow_step_counts to dispatch_reader;
grant select (issue, task, runs, generation, started, id) on public.workflow_step_groups to dispatch_reader;
