-- 20270102055900_workflow_task_readiness_from_ci_record.up.sql
-- owe_workflow_task_readiness hears from Dispatch's CI record, and no longer from the head_checks of
-- github_readiness, which checks of a pull request's head its branch rules require and how each
-- stands. A change of one of them owes the issue a new answer.
--
-- The rest is the text of 20270102035900, which starts from the issues that hold a task slot. Any
-- later version of the function keeps that start: one that starts from every pull request of the
-- repository holds up each webhook of it. TestWorkflowTaskReadinessStartsFromTheTasks guards it.
--
-- The release before calls the function with the same arguments and reads the same rows, so the way
-- back is an image rollback alone.
create or replace function public.owe_workflow_task_readiness(p_repo text, p_number integer, p_base text) returns void
language sql as $fn$
    with running as materialized (
        select holder.issue_key from (
            select distinct issue_key from workflow_task_slots where p_number = 0
        ) holder
        cross join lateral (
            select from issues where key = holder.issue_key and closed_at is null
            offset 0
        ) still_open
    ), owned as materialized (
        select p_number as number where p_number <> 0
        union
        select linked.number from running
        cross join lateral (
            select repo, number from workflow_task_pull_requests where issue_key = running.issue_key
            offset 0
        ) linked
        where linked.repo = p_repo
        union
        select named.number from running
        cross join lateral (
            select repo, number from pull_request_heads where issue_key = running.issue_key
            offset 0
        ) named
        where lower(named.repo) = p_repo
    ), owed as (
        insert into workflow_task_github_readiness_owed as held (issue_key, repository, number, head, basis, pending)
        select i.key, w.repo, w.number, h.head_sha, jsonb_build_array(
            w.github_readiness->>'base_ref', w.github_readiness->>'base', w.github_readiness->>'review',
            w.github_readiness->>'conflict', w.github_readiness->>'non_candidate', w.github_readiness->'head_approvals',
            w.github_readiness->'all_approvals_current',
            w.github_readiness->'open_review_requests',
            workflow_task_readiness_policy_ref(h.base_ref, h.head_sha, w.stack_head, w.stack_base, w.stack_base_ref),
            ended.checks, w.github_readiness#>'{rules,reviews}', w.github_readiness#>'{rules,required}',
            w.github_readiness#>'{rules,checks}', w.github_readiness#>'{rules,ref}', w.github_readiness#>'{rules,policy_at}',
            workflow_task_readiness_base_tip(h.base_ref, tip.sha, tip.observed_at, r.default_branch, r.base_sha, greatest(r.read_at, r.base_moved_at)),
            (select max(p.recorded_at) from merge_window_readiness_policy_fences p where p.repo = w.repo)), true
        from owned
        cross join lateral (
            select * from pull_request_window_facts facts
            where facts.repo = p_repo and facts.number = owned.number
            offset 0
        ) w
        join workflow_task_readiness_repositories watched on watched.repo = w.repo
        cross join lateral (
            select head_sha, base_ref, issue_key, attribution_complete from pull_request_heads
            where lower(repo) = w.repo and number = w.number
            order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1
        ) h
        left join workflow_task_readiness_base_tips tip on tip.repo = w.repo and tip.base_ref = h.base_ref
        left join merge_window_repositories r on r.repo = w.repo
        left join workflow_task_pull_requests b on b.repo = w.repo and b.number = w.number
        cross join lateral (
            select coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end) as key
            offset 0
        ) owner
        cross join lateral (
            select key from issues
            where key = owner.key
              and closed_at is null and exists (select from workflow_task_slots s where s.issue_key = issues.key offset 0)
            offset 0
        ) i
        cross join lateral (
            select jsonb_build_array(
                (select jsonb_agg(jsonb_build_array(run.name, run.app_id, run.check_run_id, run.status, run.unresolved)
                        order by run.check_run_id)
                    from ci_check_runs run
                    where lower(run.repo) = p_repo and run.head_sha = h.head_sha and not run.stub
                      and w.github_readiness#>'{rules,required}' ? run.name),
                (select jsonb_agg(jsonb_build_array(status.context, status.state) order by status.context)
                    from ci_commit_statuses status
                    where lower(status.repo) = p_repo and status.head_sha = h.head_sha
                      and w.github_readiness#>'{rules,required}' ? status.context)) as checks
            offset 0
        ) ended
        where (p_base = '' or h.base_ref = p_base or w.github_readiness#>>'{rules,ref}' = p_base)
          and coalesce(w.github_readiness->>'head', h.head_sha) = h.head_sha
        order by w.repo, w.number, i.key
        on conflict (issue_key, repository, number) do update
        set head = excluded.head, basis = excluded.basis, pending = true
        where (held.head, held.basis) is distinct from (excluded.head, excluded.basis)
        returning issue_key
    )
    select check_states_owe(issue_key) from owed;
$fn$;
