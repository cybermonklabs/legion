-- 20270101055000_graph_store_copy_functions.up.sql — copy a priority's or a workflow's row into the graph.
--
-- The triggers of the next migration call these two functions for each write of priority_nodes,
-- priority_tuples, workflow_nodes and workflow_tuples. They run as their owner, because the writer of
-- a step need not be able to write every row of the graph.
--
-- graph_copy_store_node writes the whole row, also for an update of a row that the background job did
-- not copy yet: the job then finds the row and leaves it. graph_nodes has a project, which the old
-- tables lack and by which the graph decides who may read a node. It is the project of the node's
-- issue, which never changes. A node gets its attributes, and with them its issue, only in the
-- statement after the one that makes it, so the project comes with that one. A priority has none.
--
-- graph_copy_store_tuples takes as its argument the distance that the migration before this one keeps
-- free for the facts of its table. A fact is written once and never changes, so one that stands is the
-- same.
create function public.graph_copy_store_node() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    delete from public.graph_nodes where kind = old.kind and id = old.id;
    return null;
  end if;
  insert into public.graph_nodes as held
    (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
  values (new.kind, new.id, new.supertag, new.visibility, new.state, new.attributes, new.made_at, new.made_by, new.source_event,
    (select i.project_key from public.issues i where i.key = new.attributes->>'issue'))
  on conflict (kind, id) do update set
    supertag = excluded.supertag, visibility = excluded.visibility, state = excluded.state,
    attributes = excluded.attributes, made_at = excluded.made_at, made_by = excluded.made_by,
    source_event = excluded.source_event, project_key = coalesce(held.project_key, excluded.project_key);
  return null;
end
$$;

create function public.graph_copy_store_tuples() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  select w.seq + tg_argv[0]::bigint, w.from_kind, w.from_id, w.kind, w.to_kind, w.to_id, w.at, w.who, w.source_event, w.asserted
  from written w order by w.seq
  on conflict (seq) do nothing;
  return null;
end
$$;

revoke execute on function public.graph_copy_store_node(), public.graph_copy_store_tuples() from public;
