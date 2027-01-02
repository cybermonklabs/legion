set local lock_timeout = '500ms';
lock table public.graph_nodes, public.graph_tuples
in share row exclusive mode nowait;

create or replace trigger graph_nodes_block_schema_written after insert or update on public.graph_nodes
    for each row when (new.kind = any (array['supertag', 'attribute'])) execute function public.block_schema_changed();

create or replace trigger graph_tuples_question_revisions_changed after update on public.graph_tuples
  for each row when (((old.kind = 'copied_from' and old.to_kind = 'ask') or (new.kind = 'copied_from' and new.to_kind = 'ask')))
  execute function public.graph_tuples_question_revisions();
delete from public.schema_migrations where version = 20270102100003;
