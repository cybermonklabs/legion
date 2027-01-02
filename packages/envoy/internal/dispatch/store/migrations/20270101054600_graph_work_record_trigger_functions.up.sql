-- 20270101054600_graph_work_record_trigger_functions.up.sql — five functions that do nothing yet.
--
-- The triggers of priority_tuples, workflow_nodes and workflow_tuples keep the members of a priority,
-- the order of the steps and the merge windows right. A later release makes the graph the only store
-- of these rows, and then the same work has to start from graph_nodes and graph_tuples. To make a
-- trigger locks its table, and these two are the busiest of the store. So the next two migrations
-- make the triggers now, each with a lock on one table, and the later release only replaces these
-- bodies, which locks no table. Until then the triggers of the old tables do the work alone.
create function public.graph_priority_members_recompute() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$;

create function public.graph_priority_members_exclusive() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$;

create function public.graph_step_link() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$;

create function public.graph_step_node() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$;

create function public.graph_merge_window_rows() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$;

revoke execute on function public.graph_priority_members_recompute(), public.graph_priority_members_exclusive(),
  public.graph_step_link(), public.graph_step_node(), public.graph_merge_window_rows() from public;
