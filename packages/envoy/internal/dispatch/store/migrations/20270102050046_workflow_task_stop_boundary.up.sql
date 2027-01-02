-- begin;
-- create or replace view public.workflow_task_issue_lifecycle with (security_invoker = on) as
-- select issue_key, id, seq, coalesce(payload->>'legion_label_change' = 'removed', false)
--     or payload->>'status' is distinct from 'todo' as stops_work
-- from public.events
-- where issue_key is not null and type = 'issue.updated'
--     and (payload->>'legion_label_change' = 'removed'
--         or (payload->'changed' @> '"status"'::jsonb
--             and payload->>'status' in ('backlog', 'icebox', 'triage', 'todo')
--             and ((actor->>'kind' = 'user' and actor->>'id' <> '')
--                 or payload->>'status_role' in ('person', 'controller')
--                 or (payload->>'status_role' = 'managing_architect' and payload->>'status' = 'todo'))));
-- delete from schema_version where version = 20270102050046;
-- commit;

-- A move within the parked statuses does not add a stop to a launch's history.
-- Keep the view's columns and security mode for servers already reading it.
set local lock_timeout = '3s';

create or replace view public.workflow_task_issue_lifecycle with (security_invoker = on) as
select e.issue_key, e.id, e.seq,
    coalesce(e.payload->>'legion_label_change' = 'removed', false)
        or e.payload->>'status' is distinct from 'todo' as stops_work
from public.events e
where e.issue_key is not null and e.type = 'issue.updated' and (
    (case when e.payload ? 'task_stops' then e.payload->'task_stops' = 'true'::jsonb
        else e.payload->>'legion_label_change' = 'removed'
            or (e.payload->>'status' = 'backlog' and e.payload->'status_rights' = 'true'::jsonb
                and not coalesce(e.payload->'changed' ? 'status', false))
            or (e.payload->'changed' ? 'status' and e.payload->>'status' in ('backlog', 'icebox', 'triage')
                and coalesce((
                    select previous.payload->>'status' from public.events previous
                    where previous.issue_key = e.issue_key and previous.seq < e.seq
                        and previous.type in ('issue.created', 'issue.updated', 'issue.closed', 'issue.reopened')
                        and previous.payload ? 'status'
                    order by previous.seq desc limit 1
                ), '') not in ('backlog', 'icebox', 'triage'))
        end and (e.payload->>'status_role' is distinct from 'managing_parent'
            or e.payload->>'legion_label_change' = 'removed'))
    or (e.payload->'changed' ? 'status' and e.payload->>'status' = 'todo' and
        case when e.payload ? 'task_resumes' then e.payload->'task_resumes' = 'true'::jsonb
        else (e.actor->>'kind' = 'user' and e.actor->>'id' <> '')
            or e.payload->>'status_role' in ('person', 'managing_architect')
            or (e.payload->>'status_role' = 'controller' and nullif(e.payload->>'parent', '') is not null)
        end)
);
