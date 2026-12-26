-- An absent-job result reads its recording issue's plan, steps and role
-- holders, but can belong to a check on a different issue.
create function check_states_owe_ci_attesters(p_recorders text[]) returns text[] language plpgsql as $$
declare
    owed text[];
begin
    owed := array(
        select distinct r.check_issue_key
        from check_results r
        where r.issue_key = any(p_recorders) and r.ci_absent
    );
    perform check_states_owe(issue) from unnest(owed) as checks(issue);
    return owed;
end $$;

create or replace function merge_window_workflow_rows() returns trigger language plpgsql as $$
declare
    issue text := new.attributes ->> 'issue';
    owed text[] := '{}';
begin
    if new.kind = 'plan' then
        owed := array_append(check_states_owe_ci_attesters(array[issue]), issue);
    elsif new.kind = 'step' then
        if (old.attributes -> 'generation', old.attributes -> 'task', old.attributes -> 'step',
            old.attributes -> 'kind', old.attributes -> 'role', old.attributes -> 'type',
            old.attributes -> 'started_at', old.attributes -> 'ended_at', old.attributes -> 'agent',
            old.attributes -> 'session', old.attributes -> 'repo', old.attributes -> 'pull_request')
           is distinct from
           (new.attributes -> 'generation', new.attributes -> 'task', new.attributes -> 'step',
            new.attributes -> 'kind', new.attributes -> 'role', new.attributes -> 'type',
            new.attributes -> 'started_at', new.attributes -> 'ended_at', new.attributes -> 'agent',
            new.attributes -> 'session', new.attributes -> 'repo', new.attributes -> 'pull_request') then
            owed := check_states_owe_ci_attesters(array[issue]);
        end if;
        if new.attributes ->> 'role' = 'acceptance' or
           old.attributes ->> 'pull_request' is null and new.attributes ->> 'pull_request' is not null then
            owed := array_append(owed, issue);
        end if;
    end if;
    if cardinality(owed) > 0 then
        perform merge_window_dispatch_rows(owed, 'result', new.id, clock_timestamp());
    end if;
    return null;
end $$;

create function check_states_owe_ci_role_holders() returns trigger language plpgsql as $$
declare
    recorders text[];
    owed text[];
begin
    if tg_op = 'INSERT' then
        recorders := array(select distinct issue_key from next_holders);
    elsif tg_op = 'DELETE' then
        recorders := array(select distinct issue_key from previous_holders);
    else
        recorders := array(
            select distinct coalesce(n.issue_key, p.issue_key)
            from next_holders n full join previous_holders p using (issue_key, session)
            where (n.role, n.claim, n.works_step, n.recorded_at)
                is distinct from (p.role, p.claim, p.works_step, p.recorded_at)
        );
    end if;
    if cardinality(recorders) > 0 then
        owed := check_states_owe_ci_attesters(recorders);
        if cardinality(owed) > 0 then
            perform merge_window_dispatch_rows(owed, 'result', 'issue-role-holders', clock_timestamp());
        end if;
    end if;
    return null;
end $$;

create trigger check_states_owe_ci_role_holders_insert
    after insert on issue_role_session_holders referencing new table as next_holders
    for each statement execute function check_states_owe_ci_role_holders();
create trigger check_states_owe_ci_role_holders_update
    after update on issue_role_session_holders referencing old table as previous_holders new table as next_holders
    for each statement execute function check_states_owe_ci_role_holders();
create trigger check_states_owe_ci_role_holders_delete
    after delete on issue_role_session_holders referencing old table as previous_holders
    for each statement execute function check_states_owe_ci_role_holders();
