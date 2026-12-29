create table workflow_task_readiness_repositories (repo text primary key);

create function workflow_task_readiness_policy_ref(base text, head text, stack_head text, stack_base text, stack_ref text)
returns text language sql immutable parallel safe as $$
    select case when stack_head = head and stack_base = base then coalesce(stack_ref, base) else base end;
$$;

create function workflow_task_readiness_base_tip(base text, tip text, tip_at timestamptz, trunk text, trunk_sha text, trunk_at timestamptz)
returns text language sql immutable parallel safe as $$
    select case when base = trunk and trunk_sha <> '' and (tip_at is null or trunk_at > tip_at)
        then trunk_sha else tip end;
$$;

create function owe_workflow_task_readiness(p_repo text, p_number integer, p_base text) returns void language sql as $$
    with owed as (
        insert into workflow_task_github_readiness_owed as held (issue_key, repository, number, head, basis, pending)
        select i.key, w.repo, w.number, h.head_sha, jsonb_build_array(
            w.github_readiness->>'base_ref', w.github_readiness->>'base', w.github_readiness->>'review',
            w.github_readiness->>'conflict', w.github_readiness->>'non_candidate', w.github_readiness->'head_approvals',
            w.github_readiness->'all_approvals_current',
            w.github_readiness->'open_review_requests',
            workflow_task_readiness_policy_ref(h.base_ref, h.head_sha, w.stack_head, w.stack_base, w.stack_base_ref),
            w.github_readiness->'head_checks', w.github_readiness#>'{rules,reviews}', w.github_readiness#>'{rules,required}',
            w.github_readiness#>'{rules,checks}', w.github_readiness#>'{rules,ref}', w.github_readiness#>'{rules,policy_at}',
            workflow_task_readiness_base_tip(h.base_ref, tip.sha, tip.observed_at, r.default_branch, r.base_sha, greatest(r.read_at, r.base_moved_at)),
            (select max(p.recorded_at) from merge_window_readiness_policy_fences p where p.repo = w.repo)), true
        from pull_request_window_facts w
        join workflow_task_readiness_repositories watched on watched.repo = w.repo
        cross join lateral (
            select head_sha, base_ref, issue_key, attribution_complete from pull_request_heads
            where lower(repo) = w.repo and number = w.number
            order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1
        ) h
        left join workflow_task_readiness_base_tips tip on tip.repo = w.repo and tip.base_ref = h.base_ref
        left join merge_window_repositories r on r.repo = w.repo
        left join workflow_task_pull_requests b on b.repo = w.repo and b.number = w.number
        join issues i on i.key = coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end)
        where w.repo = p_repo and (p_number = 0 or w.number = p_number)
          and (p_base = '' or h.base_ref = p_base or w.github_readiness#>>'{rules,ref}' = p_base)
          and coalesce(w.github_readiness->>'head', h.head_sha) = h.head_sha
          and i.closed_at is null and exists (select from workflow_task_slots s where s.issue_key = i.key)
        order by w.repo, w.number, i.key
        on conflict (issue_key, repository, number) do update
        set head = excluded.head, basis = excluded.basis, pending = true
        where (held.head, held.basis) is distinct from (excluded.head, excluded.basis)
        returning issue_key
    )
    select check_states_owe(issue_key) from owed;
$$;

create function owe_workflow_task_readiness_write() returns trigger language plpgsql as $$
begin
    if new.github_readiness is not null or (tg_op = 'UPDATE' and old.github_readiness is not null) then
        perform owe_workflow_task_readiness(lower(new.repo), new.number, '');
    end if;
    return new;
end $$;

create trigger owe_workflow_task_readiness_write
    after insert or update of github_readiness, stack_head, stack_base, stack_base_ref on pull_request_window_facts
    for each row execute function owe_workflow_task_readiness_write();

create function owe_workflow_task_readiness_trunk() returns trigger language plpgsql as $$
begin
    if tg_op = 'UPDATE' and old.default_branch is distinct from new.default_branch then
        insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at)
        select lower(old.repo), old.default_branch, nullif(old.base_sha, ''), greatest(old.read_at, old.base_moved_at)
        where exists (select from workflow_task_readiness_repositories watched where watched.repo = lower(old.repo))
        on conflict (repo, base_ref) do update
        set sha = excluded.sha, observed_at = excluded.observed_at
        where held.observed_at < excluded.observed_at;
        perform owe_workflow_task_readiness(lower(new.repo), 0, '');
    elsif tg_op = 'INSERT' or (old.default_branch, old.base_sha) is distinct from (new.default_branch, new.base_sha) then
        perform owe_workflow_task_readiness(lower(new.repo), 0, new.default_branch);
    end if;
    return new;
end $$;

create constraint trigger owe_workflow_task_readiness_trunk
    after insert or update of default_branch, base_sha on merge_window_repositories
    deferrable initially deferred
    for each row execute function owe_workflow_task_readiness_trunk();
