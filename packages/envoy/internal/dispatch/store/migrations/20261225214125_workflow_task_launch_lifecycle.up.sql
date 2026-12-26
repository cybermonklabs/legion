-- replaces: 20261225214125_workflow_task_launch_lifecycle.up.sql sha256:514e9a1b482ed47c34566d54fb7ea9f4cc47bb02007b5007a8dbec3ba103562f
-- The earlier text left an unused event ID on an empty launch table. Existing cutoffs still stand.
-- Preserve existing bindings and compare them with lifecycle events allocated after this migration.
-- Record the frontier on the initial insert, including a legacy binding later converted to task custody.
-- Older binaries can still write the table and ignore the extra column during a rollback.
lock table workflow_run_launches in access exclusive mode;

do $$
begin
    execute format('alter table workflow_run_launches add column team_lifecycle_event_id bigint default %s',
        case when exists (select 1 from workflow_run_launches) then nextval('events_id_seq') else 0 end);
end;
$$;

alter table workflow_run_launches alter column team_lifecycle_event_id drop default;

create view workflow_task_issue_lifecycle as
select issue_key, id, seq, coalesce(payload->>'legion_label_change' = 'removed', false)
    or payload->>'status' is distinct from 'todo' as stops_work
from events
where issue_key is not null and type = 'issue.updated'
    and (payload->>'legion_label_change' = 'removed'
        or (payload->'changed' @> '"status"'::jsonb
            and payload->>'status' in ('backlog', 'icebox', 'triage', 'todo')
            and ((actor->>'kind' = 'user' and actor->>'id' <> '') or payload->>'status_role' = 'controller')));

create function record_launch_team_lifecycle() returns trigger language plpgsql as $$
begin
    select case when team.closed_at is null and lifecycle.stops_work then null
        else coalesce(binding_event.id, lifecycle.id, 0) end
    into new.team_lifecycle_event_id
    from issues team
    left join events binding_event on binding_event.issue_key = team.key and binding_event.seq = team.last_seq
    left join lateral (
        select e.id, e.stops_work from workflow_task_issue_lifecycle e
        where e.issue_key = team.key
        order by e.seq desc limit 1
    ) lifecycle on true
    where team.key = coalesce((select nullif(a.task->>'team_issue', '')
        from workflow_task_attempts a where a.issue_key = new.issue_key and a.id = new.run_id), new.issue_key);
    return new;
end;
$$;

create trigger workflow_run_launch_team_lifecycle
before insert on workflow_run_launches for each row execute function record_launch_team_lifecycle();
