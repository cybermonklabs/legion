-- 20270102070200_priority_nodes_view.up.sql — priority_nodes becomes a view of graph_nodes.
--
-- graph_nodes is the one place of each priority from here on. The view keeps the old name for the
-- builds that still read and write it: PostgreSQL passes each of their inserts, updates, conflict
-- targets and row locks on to graph_nodes. A later release drops the view.
--
-- The condition hides the kinds from the planner behind coalesce. Where it sees them, it counts the kind
-- of the view and the kind of the statement as two conditions, expects too few rows, and leaves out the
-- index on the attributes.
--
-- The fill of the row keys stops walking the old name: its row in key_fills ends here, before the table goes.
--
-- It has no down file. The rows are in the graph alone once a write has gone through the view, and a
-- rollback to the release before is a rollback of the image: that build reads and writes the view.
set local lock_timeout = '500ms';
lock table public.priority_nodes in access exclusive mode;

do $$ begin
  if exists (select from public.priority_nodes) and not exists (
      select from public.table_copies where copy = 'graph_stores' and proved_at is not null) then
    raise exception 'priority_nodes holds rows that the graph is not proved to hold'
      using hint = 'First run a release that has 20270101055100_graph_store_copy and not this migration, until its job has stored proved_at in table_copies.';
  end if;
end $$;

insert into public.key_fills (table_name, done_at) values ('priority_nodes', now())
on conflict (table_name) do update set done_at = coalesce(key_fills.done_at, excluded.done_at);
do $$ declare differ bigint; begin
  select count(*) into differ
  from public.priority_nodes o full join (select * from public.graph_nodes where kind in ('priority')) g on g.kind = o.kind and g.id = o.id
  where (o.supertag, o.visibility, o.state, o.attributes, o.made_at, o.made_by, o.source_event) is distinct from
    (g.supertag, g.visibility, g.state, g.attributes, g.made_at, g.made_by, g.source_event);
  if differ <> 0 then
    raise exception '% nodes of priority_nodes differ from the graph', differ;
  end if;
end $$;

-- legion-envoy-v103.0.0 reads and writes priority_nodes, and the view of this name keeps both.
-- squawk-ignore ban-drop-table
drop table public.priority_nodes;
create view priority_nodes with (security_invoker = true) as
  select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event,
    subject_project as project_key, owner, subject_parties as parties
  from graph_nodes where coalesce(kind in ('priority'), false);
alter view priority_nodes alter column attributes set default '{}'::jsonb;
do $$ begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, owner, parties) on priority_nodes to dispatch_reader;
  end if;
end $$;
