do $$
begin
    perform pg_advisory_xact_lock(hashtext('ci_lane_controls'));
    if (select op from ci_lane_controls order by generation desc limit 1) = 'activate' then
        raise exception 'suspend the CI lane before rolling back the targeted check suite repair';
    end if;
    if exists (select 1 from ci_event_held where effect = 'ci_read_check_suite') then
        raise exception 'drain the pending targeted check suite reads before rolling back the repair';
    end if;
end;
$$;

create or replace function ci_suite_current(suite bigint, updated timestamptz, completed_attempt smallint)
returns boolean language sql stable as $$
    select case
        when n.attempt is null or n.attempt <= 1 then true
        when n.started is not null and updated > n.started then true
        when n.started is not null and updated < n.started then false
        else coalesce(completed_attempt, 0) >= n.attempt and not exists (
            select 1 from ci_check_runs r
            left join ci_workflow_jobs j on j.job_id = r.check_run_id
            where r.check_suite_id = suite and not r.stub
                and coalesce(j.run_attempt, r.listed_attempt) = n.attempt
                and (r.started_at > updated or r.completed_at > updated))
    end
    from (
        select max(run_attempt) as attempt, (array_agg(run_started_at order by run_attempt desc))[1] as started
        from ci_workflow_runs where check_suite_id = suite and not stub
    ) n
$$;

drop function ci_suite_completion_bound(bigint, text, text, integer);

alter table ci_check_suites drop column repair_attempt;
