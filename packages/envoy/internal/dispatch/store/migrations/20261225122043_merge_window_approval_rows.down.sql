drop trigger merge_window_gated_steps_rows on projects;
drop function merge_window_gated_steps_rows();

create or replace function merge_window_event_rows() returns trigger language plpgsql as $$
declare
    moved jsonb := coalesce(new.payload -> 'changed', '[]'::jsonb);
begin
    if new.issue_key is null then
        return null;
    end if;
    case new.type
    when 'issue.updated' then
        if moved ?| array['rank', 'priority', 'resolved_priority', 'priority_from', 'parent'] then
            perform merge_window_dispatch_rows(array[new.issue_key], 'rank', new.id::text, new.created_at);
        end if;
        if moved ? 'external_links' then
            perform merge_window_dispatch_rows(array[new.issue_key], 'issue_link', new.id::text, new.created_at);
        end if;
    when 'issue.pull_request_attribution_changed' then
        if new.payload ->> 'repo' <> '' and new.payload ->> 'number' ~ '^[0-9]{1,9}$' then
            insert into merge_window_dispatch_changes (repo, number, kind, source_id, changed_at)
            select new.payload ->> 'repo', (new.payload ->> 'number')::integer, 'issue_link', new.id::text, new.created_at
            where exists (select from merge_window_repositories);
        end if;
    when 'result.recorded', 'result.retracted' then
        perform merge_window_dispatch_rows(array[new.issue_key, new.payload ->> 'issue'], 'result', new.id::text, new.created_at);
    else
        null;
    end case;
    return null;
end $$;

drop function merge_window_gate_document(text, text);

delete from schema_migrations where version = 20261225122043;
