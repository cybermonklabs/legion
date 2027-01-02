-- A person's authorized Todo can end a stop while the row already displays Todo.
-- Preserve old stop rows so a later resume cannot revive a launch bound before the stop.
set local lock_timeout = '3s';

-- A filing's parked status is only placement unless the issue already holds work.
-- A grant, not a launch binding, is the earliest task authority a stop must fence.
create function public.workflow_task_status_stop(team_issue text, event_seq integer, event_payload jsonb)
returns boolean language sql stable parallel safe security invoker as $$
    with placement as (
        select previous.seq, previous.payload->>'status' as status from public.events previous
        where previous.issue_key = team_issue and previous.seq < event_seq and previous.payload ? 'status'
            and (previous.type in ('issue.created', 'issue.closed', 'issue.reopened')
                or previous.type = 'issue.updated' and previous.payload->'changed' @> '"status"'::jsonb)
        order by previous.seq desc limit 1
    )
    select case when event_payload->'changed' @> '"status"'::jsonb
        and event_payload->>'status' in ('backlog', 'icebox', 'triage')
        and coalesce(placement.status, '') not in ('backlog', 'icebox')
        and event_payload->>'legion_label_change' is distinct from 'removed' then
        (placement.status is distinct from 'triage' and
            (coalesce(event_payload->>'legion_label_change' = 'added', false) or exists (
                select from jsonb_array_elements_text(coalesce(nullif(event_payload->'labels', 'null'::jsonb), '[]'::jsonb)) label
                where lower(label) = 'legion')))
        or exists (select from public.workflow_task_attempts a
            where a.issue_key = team_issue
                and coalesce(nullif(a.task->>'team_issue', ''), a.issue_key) = team_issue
                and (a.task->>'team_seq')::bigint < event_seq
                and (placement.status is distinct from 'triage' or (a.task->>'team_seq')::bigint >= placement.seq))
        else false end
    from (values (1)) anchor(n) left join placement on true
$$;

-- A later parent edit cannot change who may end a recorded stop.
create function public.workflow_task_stop_before(team_issue text, before_seq bigint)
returns table (stop_seq integer, child boolean)
language sql stable parallel safe security invoker as $$
    select stop.seq, coalesce(tree.child,
        split_part(coalesce(stop.payload->>'parent', case when stop.type = 'issue.stopped' then (
            select before_stop.payload->>'parent' from public.events before_stop
            where before_stop.issue_key = team_issue and before_stop.seq < stop.seq
                and before_stop.type in ('issue.created', 'issue.updated', 'issue.closed')
            order by before_stop.seq desc limit 1) end), '-', 1) = split_part(team_issue, '-', 1), false)
    from (
        select stop.seq, stop.type, stop.payload, stop.created_at from public.events stop
        where stop.issue_key = team_issue and stop.seq < before_seq
            and (stop.type = 'issue.stopped'
                or (stop.type in ('issue.updated', 'issue.closed') and stop.payload->>'legion_label_change' = 'removed')
                or (stop.type = 'issue.closed' and stop.payload #>> '{close,disposition}' = 'cancelled')
                or (stop.type = 'issue.updated'
                    and ((stop.payload->>'status' = 'backlog' and stop.payload->'status_rights' = 'true'::jsonb
                          and not coalesce(stop.payload->'changed' ? 'status', false))
                        or public.workflow_task_status_stop(team_issue, stop.seq, stop.payload))))
        order by stop.seq desc limit 1
    ) stop
    left join lateral (
        select case when jsonb_typeof(o.value) = 'string' and o.value #>> '{}' <> ''
            then o.value #>> '{}' <> team_issue end as child
        from public.legion_observations o
        where o.project = split_part(team_issue, '-', 1) and o.issue_key = team_issue
            and o.field = 'tree' and o.observed_at <= stop.created_at
        order by o.observed_at desc limit 1
    ) tree on true;
$$;

create or replace view public.workflow_task_issue_lifecycle with (security_invoker = on) as
with updates as (
    select issue_key, id, seq, payload,
        payload->>'status' as status,
        coalesce(payload->>'legion_label_change' = 'removed', false) as label_removed,
        coalesce(payload->'changed' @> '"status"'::jsonb, false) as status_changed,
        coalesce(actor->>'kind' = 'user' and actor->>'id' <> '', false) as person,
        coalesce(payload->>'status_role' = 'controller', false) as controller
    from events where issue_key is not null and type = 'issue.updated'
)
select e.issue_key, e.id, e.seq, e.label_removed or e.status is distinct from 'todo' as stops_work
from updates e
where e.label_removed
    or ((e.person or e.controller) and public.workflow_task_status_stop(e.issue_key, e.seq, e.payload))
    or (e.status = 'todo' and ((e.controller and e.status_changed
            and exists (select from public.workflow_task_stop_before(e.issue_key, e.seq) stop where stop.child))
        or (e.person and (e.status_changed or (
            e.payload->'todo_after_stop' between '1'::jsonb and to_jsonb(e.seq - 1)
            and exists (select from public.workflow_task_stop_before(e.issue_key, e.seq) stop
                where not stop.child and e.payload->'todo_after_stop' = to_jsonb(stop.stop_seq))))))
        and (select label.payload->>'legion_label_change' from events label
            where label.issue_key = e.issue_key and label.seq <= e.seq
                and label.payload->>'legion_label_change' in ('added', 'removed')
            order by label.seq desc limit 1) is distinct from 'removed');

-- A verified close lets the current retrospective finish. Once the issue reopens,
-- bindings made before that close cannot return to work, even after another close.
create function public.workflow_task_launch_crossed_verified_reopen(team_issue text, binding_event_id bigint)
returns boolean language sql stable parallel safe security invoker
return exists (
    select from public.events closed
    where closed.issue_key = team_issue and closed.id > binding_event_id
        and closed.type = 'issue.closed' and closed.payload #>> '{close,disposition}' = 'verified'
        and exists (
            select from public.events reopened
            where reopened.issue_key = closed.issue_key and reopened.seq > closed.seq
                and reopened.type = 'issue.updated' and reopened.payload->'changed' @> '"status"'::jsonb
                and reopened.payload->>'status' <> 'done'
        )
);
