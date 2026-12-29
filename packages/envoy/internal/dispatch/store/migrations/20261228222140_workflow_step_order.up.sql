-- Index the order of a run within its task and the order of unplanned tasks by their first run.
-- Keep the projection for earlier releases and COPY, without a foreign key that changes TRUNCATE.
-- Install the triggers under a short lock and fill existing runs in separate committed batches.
-- Writers and fills lock the node first, then the issue count before they read the task's first run.
-- Acquire the count before reading the first run so READ COMMITTED includes a writer that just committed.
-- Writers store starts in UTC RFC3339Nano with a four-digit year. Pad fractions and compare
-- text because timestamptz does not accept year 0000. A missing start sorts first.
-- Writers insert the node before its tuples. An inserted node with empty attributes is skipped.
set local lock_timeout = '500ms';

create table public.workflow_step_order (
  edge bigint primary key,
  id text collate "C" not null,
  issue text not null,
  task text not null,
  generation bigint not null,
  started text collate "C" not null
);
create index workflow_step_order_id on public.workflow_step_order (id);
create index workflow_step_order_task on public.workflow_step_order (issue, task, generation, started, id);

create table public.workflow_step_groups (
  issue text not null,
  task text not null,
  runs bigint not null,
  generation bigint not null,
  started text collate "C" not null,
  id text collate "C" not null,
  primary key (issue, task)
);
create index workflow_step_groups_first on public.workflow_step_groups (issue, generation, started, id);

create table public.workflow_step_counts (
  issue text primary key,
  runs bigint not null
);

create table public.workflow_step_fill (
  singleton boolean primary key default true check (singleton),
  after_id text not null default '',
  done boolean not null default false
);
insert into public.workflow_step_fill default values;

grant select (edge, id, issue, task, generation, started) on public.workflow_step_order to dispatch_reader;
grant select (issue, task, runs, generation, started, id) on public.workflow_step_groups to dispatch_reader;
grant select (issue, runs) on public.workflow_step_counts to dispatch_reader;
grant select (singleton, after_id, done) on public.workflow_step_fill to dispatch_reader;

create function public.workflow_step_group_changed(p_issue text, p_task text, delta bigint)
returns void language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  first_run record;
  total bigint;
begin
  insert into public.workflow_step_counts as c (issue, runs) values (p_issue, delta)
  on conflict (issue) do update set runs = c.runs + excluded.runs returning runs into total;

  select generation, started, id into first_run
  from public.workflow_step_order where issue = p_issue and task = p_task
  order by generation, started, id limit 1;

  if found then
    insert into public.workflow_step_groups as g (issue, task, runs, generation, started, id)
    values (p_issue, p_task, delta, first_run.generation, first_run.started, first_run.id)
    on conflict (issue, task) do update set runs = g.runs + excluded.runs,
      generation = excluded.generation, started = excluded.started, id = excluded.id;
  else
    delete from public.workflow_step_groups where issue = p_issue and task = p_task;
  end if;
  if total = 0 then
    delete from public.workflow_step_counts where issue = p_issue;
  end if;
end
$$;

create function public.workflow_step_order_changed() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'UPDATE' and (old.issue, old.task) = (new.issue, new.task) then
    perform public.workflow_step_group_changed(new.issue, new.task, 0);
    return null;
  end if;
  if tg_op in ('DELETE', 'UPDATE') then
    perform public.workflow_step_group_changed(old.issue, old.task, -1);
  end if;
  if tg_op in ('INSERT', 'UPDATE') then
    perform public.workflow_step_group_changed(new.issue, new.task, 1);
  end if;
  return null;
end
$$;

create trigger workflow_step_order_changed after insert or update or delete on public.workflow_step_order
  for each row execute function public.workflow_step_order_changed();
alter table public.workflow_step_order enable always trigger workflow_step_order_changed;

create function public.workflow_sync_step(p_id text) returns void
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  perform 1 from public.workflow_nodes where kind = 'step' and id = p_id for no key update;
  if not found then
    delete from public.workflow_step_order where id = p_id collate "C";
    return;
  end if;

  delete from public.workflow_step_order o where o.id = p_id collate "C" and not exists (
    select 1 from public.workflow_tuples t where t.seq = o.edge and t.from_kind = 'step' and t.from_id = p_id
      and t.kind = 'part_of' and t.to_kind = 'issue' and t.asserted
  );

  insert into public.workflow_step_order as o (edge, id, issue, task, generation, started)
  select t.seq, p_id, t.to_id, coalesce(n.attributes->>'task', ''),
    coalesce((n.attributes->>'generation')::bigint, 0),
    coalesce(left(n.attributes->>'started_at', 19) ||
      rpad(split_part(split_part(n.attributes->>'started_at', '.', 2), 'Z', 1), 9, '0'), '')
  from public.workflow_nodes n
  join public.workflow_tuples t on t.from_kind = n.kind and t.from_id = n.id
  where n.kind = 'step' and n.id = p_id and t.kind = 'part_of' and t.to_kind = 'issue' and t.asserted
  on conflict (edge) do update set id = excluded.id, issue = excluded.issue, task = excluded.task,
    generation = excluded.generation, started = excluded.started
  where (o.id, o.issue, o.task, o.generation, o.started) is distinct from
    (excluded.id, excluded.issue, excluded.task, excluded.generation, excluded.started);
end
$$;

create function public.workflow_sync_step_node() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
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
$$;

create function public.workflow_sync_step_link() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op in ('DELETE', 'UPDATE') and
    old.from_kind = 'step' and old.kind = 'part_of' and old.to_kind = 'issue' and old.asserted then
    perform public.workflow_sync_step(old.from_id);
    if tg_op = 'DELETE' or old.from_id = new.from_id then
      return null;
    end if;
  end if;
  if tg_op in ('INSERT', 'UPDATE') and
    new.from_kind = 'step' and new.kind = 'part_of' and new.to_kind = 'issue' and new.asserted then
    perform public.workflow_sync_step(new.from_id);
  end if;
  return null;
end
$$;

create function public.workflow_truncate_step_order() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  truncate public.workflow_step_order, public.workflow_step_groups, public.workflow_step_counts;
  return null;
end
$$;

create trigger workflow_step_node_insert after insert on public.workflow_nodes
  for each row when (new.kind = 'step' and new.attributes <> '{}') execute function public.workflow_sync_step_node();
create trigger workflow_step_node_update after update of kind, id, attributes on public.workflow_nodes
  for each row when ((old.kind = 'step' or new.kind = 'step') and
    ((old.kind, old.id) is distinct from (new.kind, new.id) or
      (old.attributes->'generation', old.attributes->'task', old.attributes->'started_at') is distinct from
      (new.attributes->'generation', new.attributes->'task', new.attributes->'started_at')))
  execute function public.workflow_sync_step_node();
create trigger workflow_step_node_delete after delete on public.workflow_nodes
  for each row when (old.kind = 'step') execute function public.workflow_sync_step_node();
create trigger workflow_step_node_truncate after truncate on public.workflow_nodes
  for each statement execute function public.workflow_truncate_step_order();
alter table public.workflow_nodes enable always trigger workflow_step_node_insert;
alter table public.workflow_nodes enable always trigger workflow_step_node_update;
alter table public.workflow_nodes enable always trigger workflow_step_node_delete;
alter table public.workflow_nodes enable always trigger workflow_step_node_truncate;

create trigger workflow_step_link_insert after insert on public.workflow_tuples
  for each row when (new.from_kind = 'step' and new.kind = 'part_of' and new.to_kind = 'issue' and new.asserted)
  execute function public.workflow_sync_step_link();
create trigger workflow_step_link_update after update of seq, from_kind, from_id, kind, to_kind, to_id, asserted on public.workflow_tuples
  for each row when ((old.from_kind = 'step' and old.kind = 'part_of' and old.to_kind = 'issue' and old.asserted) or
    (new.from_kind = 'step' and new.kind = 'part_of' and new.to_kind = 'issue' and new.asserted))
  execute function public.workflow_sync_step_link();
create trigger workflow_step_link_delete after delete on public.workflow_tuples
  for each row when (old.from_kind = 'step' and old.kind = 'part_of' and old.to_kind = 'issue' and old.asserted)
  execute function public.workflow_sync_step_link();
create trigger workflow_step_link_truncate after truncate on public.workflow_tuples
  for each statement execute function public.workflow_truncate_step_order();
alter table public.workflow_tuples enable always trigger workflow_step_link_insert;
alter table public.workflow_tuples enable always trigger workflow_step_link_update;
alter table public.workflow_tuples enable always trigger workflow_step_link_delete;
alter table public.workflow_tuples enable always trigger workflow_step_link_truncate;
