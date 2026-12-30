-- The trigger's function dates a launch by the last event of its team's issue. A writer who does not see that issue
-- would leave the date empty, and an empty date says that the team was stopped. So it runs as the tables' owner.
--
-- It is a function of its own, and record_launch_team_lifecycle keeps its caller's rights: nothing of Dispatch's runs
-- that one any more. PostgreSQL asks for EXECUTE on a trigger's function when the trigger is made, not when it fires, and
-- PUBLIC may execute the old function. A role that has bound it to a table of its own would run the casts of that
-- table's column types as the tables' owner. No check here could rule that out, since it does not see a trigger that an
-- open transaction has made.
create function public.workflow_run_launch_team_lifecycle() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
    select case when team.closed_at is null and lifecycle.stops_work then null
        else coalesce(binding_event.id, lifecycle.id, 0) end
    into new.team_lifecycle_event_id
    from public.issues team
    left join public.events binding_event on binding_event.issue_key = team.key and binding_event.seq = team.last_seq
    left join lateral (
        select e.id, e.stops_work from public.workflow_task_issue_lifecycle e
        where e.issue_key = team.key
        order by e.seq desc limit 1
    ) lifecycle on true
    where team.key = coalesce((select nullif(a.task->>'team_issue', '')
        from public.workflow_task_attempts a where a.issue_key = new.issue_key and a.id = new.run_id), new.issue_key);
    return new;
end;
$$;

revoke execute on function public.workflow_run_launch_team_lifecycle() from public;

create or replace trigger workflow_run_launch_team_lifecycle
before insert on public.workflow_run_launches for each row execute function public.workflow_run_launch_team_lifecycle();
