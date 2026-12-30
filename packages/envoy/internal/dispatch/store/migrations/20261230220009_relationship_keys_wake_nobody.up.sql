-- A change of a row's keys alone tells nobody: neither the merge window nor a reader of the block types works from them.
-- PostgreSQL gives a trigger with a column list no transition tables, so the merge window's function compares the rows.
set local lock_timeout = '500ms';
lock table public.merge_window_merge_groups, public.merge_window_repositories, public.pull_request_event_window_checks, public.pull_request_reviews, public.pull_request_window_checks, public.pull_request_window_facts, public.graph_nodes
in share row exclusive mode nowait;

create or replace function public.merge_window_notify() returns trigger
language plpgsql as $$
declare
    keys constant text[] := array['target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread'];
begin
    if tg_op = 'UPDATE' then
        if exists (select to_jsonb(c) - keys from changed c except select to_jsonb(p) - keys from previous p) then
            perform pg_notify('dispatch_merge_window', '');
        end if;
    elsif exists (select from changed) then
        perform pg_notify('dispatch_merge_window', '');
    end if;
    return null;
end $$;

create or replace trigger merge_window_notify_update after update on public.merge_window_merge_groups
    referencing old table as previous new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.merge_window_repositories
    referencing old table as previous new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.pull_request_event_window_checks
    referencing old table as previous new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.pull_request_reviews
    referencing old table as previous new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.pull_request_window_checks
    referencing old table as previous new table as changed for each statement execute function public.merge_window_notify();
create or replace trigger merge_window_notify_update after update on public.pull_request_window_facts
    referencing old table as previous new table as changed for each statement execute function public.merge_window_notify();

create or replace trigger graph_nodes_block_schema_written after insert or update
    of kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties
    on public.graph_nodes for each row when (new.kind = any (array['supertag', 'attribute']))
    execute function public.block_schema_changed();
