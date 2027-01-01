set local lock_timeout = '500ms';
lock table public.merge_window_merge_groups, public.merge_window_repositories, public.pull_request_event_window_checks, public.pull_request_reviews, public.pull_request_window_checks, public.pull_request_window_facts, public.graph_nodes, public.graph_tuples
in share row exclusive mode nowait;

create or replace trigger graph_nodes_block_schema_written after insert or update on public.graph_nodes
    for each row when (new.kind = any (array['supertag', 'attribute'])) execute function public.block_schema_changed();

create or replace trigger merge_window_notify_update after update on public.merge_window_merge_groups
    referencing new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.merge_window_repositories
    referencing new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.pull_request_event_window_checks
    referencing new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.pull_request_reviews
    referencing new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.pull_request_window_checks
    referencing new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.pull_request_window_facts
    referencing new table as changed for each statement execute function public.merge_window_notify();

create or replace function public.merge_window_notify() returns trigger
language plpgsql as $$
begin
    if exists (select from changed) then
        perform pg_notify('dispatch_merge_window', '');
    end if;
    return null;
end;
$$;

create or replace trigger graph_tuples_question_revisions_changed after update on public.graph_tuples
  for each row when (((old.kind = 'copied_from' and old.to_kind = 'ask') or (new.kind = 'copied_from' and new.to_kind = 'ask')))
  execute function public.graph_tuples_question_revisions();
delete from public.schema_migrations where version = 20270102000003;
