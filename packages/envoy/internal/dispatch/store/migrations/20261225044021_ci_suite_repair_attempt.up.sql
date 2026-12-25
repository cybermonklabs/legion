-- Keep the attempt a targeted repair can prove even when a newer workflow fact arrives later.
-- An absent repair attempt leaves the existing GitHub delivery and legacy repair ordering intact.
do $$
begin
    perform pg_advisory_xact_lock(hashtext('ci_lane_controls'));
    if (select op from ci_lane_controls order by generation desc limit 1) = 'activate' then
        raise exception 'suspend the CI lane before upgrading the targeted check suite repair'
            using hint = 'Run envoy-dispatch ci-lane legacy, then suspend the active CI lane generation before the image rollout.';
    end if;
end;
$$;

-- squawk-ignore prefer-bigint-over-smallint
alter table ci_check_suites add column repair_attempt smallint;

create or replace function ci_suite_current(suite bigint, updated timestamptz, completed_attempt smallint)
returns boolean language sql stable as $$
    select case
        when (select s.repair_attempt from ci_check_suites s where s.check_suite_id = $1
            and s.updated_at = $2 and s.completed_attempt = $3) <> greatest(coalesce(n.attempt, 0), 1) then false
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
