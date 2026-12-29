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

-- dispatch_reader reads repair_attempt, since it holds no credential.
do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (repair_attempt) on public.ci_check_suites to dispatch_reader;
    end if;
end
$$;

create function ci_suite_completion_bound(suite bigint, repo_name text, head text, attempt integer)
returns timestamptz language sql stable as $$
    with workflows as (
        select run_id, status, updated_at
        from ci_workflow_runs
        where check_suite_id = $1 and lower(repo) = $2 and head_sha = $3
            and run_attempt = $4 and not stub and not gone
    )
    select greatest(
        (select max(updated_at) from workflows where status = 'completed'),
        (select max(greatest(case when r.status = 'completed' then r.completed_at end,
                            case when j.status = 'completed' then j.completed_at end))
         from ci_check_runs r
         left join ci_workflow_jobs j on j.job_id = r.check_run_id and lower(j.repo) = $2 and j.head_sha = $3
         where r.check_suite_id = $1 and lower(r.repo) = $2 and r.head_sha = $3
             and not r.stub and not r.gone and coalesce(j.run_attempt, r.listed_attempt, 1) = $4
             and (j.run_id is null or not exists (select 1 from workflows) or j.run_id in (select run_id from workflows))),
        (select max(j.completed_at)
         from ci_workflow_jobs j join workflows w on w.run_id = j.run_id
         where lower(j.repo) = $2 and j.head_sha = $3 and j.run_attempt = $4 and j.status = 'completed'))
$$;

create or replace function ci_suite_current(suite bigint, updated timestamptz, completed_attempt smallint)
returns boolean language sql stable as $$
    select case
        when s.repair_attempt <> greatest(coalesce(n.attempt, 0), 1) then false
        when s.repair_attempt is not null and s.app_id = 15368 and
            updated < ci_suite_completion_bound($1, lower(s.repo), s.head_sha, s.repair_attempt) then false
        when n.attempt is null or n.attempt <= 1 then true
        when n.started is not null and updated > n.started then true
        when n.started is not null and updated < n.started then false
        else coalesce($3, 0) >= n.attempt and not exists (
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
    left join ci_check_suites s on s.check_suite_id = $1 and s.updated_at = $2 and s.completed_attempt = $3
$$;
