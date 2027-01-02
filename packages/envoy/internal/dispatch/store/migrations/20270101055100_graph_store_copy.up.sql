-- 20270101055100_graph_store_copy.up.sql — each new write of a priority or a workflow reaches the graph too.
--
-- The graph becomes the one store of these rows. In this release the program still reads and writes the
-- old tables, and these triggers copy each write into graph_nodes and graph_tuples in the same
-- transaction, whichever build makes it. A background job (graphstore.CopyStores) copies the rows from
-- before the triggers, compares both sides, and stores the proof in table_copies. Its row stands before
-- the first trigger does.
--
-- An update trigger names the columns that hold the record, and not the keys of row security, whose
-- change copies nothing: the graph has keys of its own. PostgreSQL looks only at the columns that the
-- statement names, so a value column that a `before` trigger sets would need its cause named here too.
-- None of the four tables has such a trigger. A fact is never updated and never deleted.
--
-- The lock holds up the writes of four tables, so it waits for none of them: nowait refuses, and the
-- runner tries again.
set local lock_timeout = '500ms';
lock table public.priority_nodes, public.priority_tuples, public.workflow_nodes, public.workflow_tuples
  in share row exclusive mode nowait;

insert into public.table_copies (copy) values ('graph_stores') on conflict (copy) do nothing;

create trigger graph_store_copy after insert or delete or update of supertag, visibility, state, attributes, made_at, made_by, source_event
  on public.priority_nodes for each row execute function public.graph_copy_store_node();
create trigger graph_store_copy after insert or delete or update of supertag, visibility, state, attributes, made_at, made_by, source_event
  on public.workflow_nodes for each row execute function public.graph_copy_store_node();
create trigger graph_store_copy after insert on public.priority_tuples referencing new table as written
  for each statement execute function public.graph_copy_store_tuples('1000000000000');
create trigger graph_store_copy after insert on public.workflow_tuples referencing new table as written
  for each statement execute function public.graph_copy_store_tuples('1500000000000');
