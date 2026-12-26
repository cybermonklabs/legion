create function owe_workflow_task_readiness_write() returns trigger language plpgsql as $$
declare
    owed_issue text;
begin
    if new.github_readiness is null and (tg_op = 'INSERT' or old.github_readiness is null) then
        return new;
    end if;

    with current_pull as (
        select head_sha, issue_key, attribution_complete from pull_request_heads
        where lower(repo) = lower(new.repo) and number = new.number
        order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1
    ), owed as (
        insert into workflow_task_github_readiness_owed as held (issue_key, repository, number, head, basis, pending)
        select i.key, lower(new.repo), new.number, h.head_sha,
            jsonb_build_array(new.github_readiness->>'base_ref', new.github_readiness->>'base',
                new.github_readiness->>'review', new.github_readiness->>'conflict',
                new.github_readiness->>'non_candidate', new.github_readiness#>'{rules,ref}',
                new.github_readiness#>'{rules,reviews}', new.github_readiness#>'{rules,checks,Read}'), true
        from current_pull h
        left join workflow_task_pull_requests b on b.repo = lower(new.repo) and b.number = new.number
        join issues i on i.key = coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end)
        where h.head_sha = coalesce(new.github_readiness->>'head', h.head_sha)
          and i.closed_at is null and exists (select from workflow_task_slots s where s.issue_key = i.key)
        on conflict (issue_key, repository, number) do update
        set head = excluded.head, basis = excluded.basis, pending = true
        where (held.head, held.basis) is distinct from (excluded.head, excluded.basis)
        returning issue_key
    )
    select issue_key into owed_issue from owed;
    perform check_states_owe(owed_issue);
    return new;
end $$;

create trigger owe_workflow_task_readiness_write
    after insert or update of github_readiness on pull_request_window_facts
    for each row execute function owe_workflow_task_readiness_write();
