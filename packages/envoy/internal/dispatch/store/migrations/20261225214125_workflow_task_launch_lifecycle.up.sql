-- replaces: 20261225214125_workflow_task_launch_lifecycle.up.sql sha256:514e9a1b482ed47c34566d54fb7ea9f4cc47bb02007b5007a8dbec3ba103562f
-- replaces: 20261225214125_workflow_task_launch_lifecycle.up.sql sha256:3606c0bc456cdf13cecb52da49c9a3d71ae35110929acaf8a3e75ae62e7c3a00
-- Both earlier texts drew an event id outside the events insert to date the existing bindings.
-- A stop whose writer drew a lower id before that draw and committed after it was never counted.
-- This text draws no id. It dates each existing binding by the rule a new binding uses: the id of
-- the team's last committed event, or no cutoff while the open team's last lifecycle event stops
-- work. An event writer locks its issue row before its insert draws an id, and sets last_seq in
-- the same statement, so a stop still in flight gets an id above that cutoff and is counted.
-- A database that ran an earlier text has the schema this text makes: the same column, view,
-- function and trigger. Only the cutoffs of the bindings that existed when it ran differ, so both
-- histories run every later release (launch_lifecycle_migration_test.go).
-- Older binaries can still write the table and ignore the extra column during a rollback.
lock table workflow_run_launches in access exclusive mode;

alter table workflow_run_launches add column team_lifecycle_event_id bigint;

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

update workflow_run_launches l set team_lifecycle_event_id = (
    select case when team.closed_at is null and lifecycle.stops_work then null
        else coalesce(binding_event.id, lifecycle.id, 0) end
    from issues team
    left join events binding_event on binding_event.issue_key = team.key and binding_event.seq = team.last_seq
    left join lateral (
        select e.id, e.stops_work from workflow_task_issue_lifecycle e
        where e.issue_key = team.key
        order by e.seq desc limit 1
    ) lifecycle on true
    where team.key = coalesce((select nullif(a.task->>'team_issue', '')
        from workflow_task_attempts a where a.issue_key = l.issue_key and a.id = l.run_id), l.issue_key));
