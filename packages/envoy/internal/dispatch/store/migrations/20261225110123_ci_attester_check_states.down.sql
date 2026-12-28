drop trigger check_states_owe_ci_role_holders_delete on issue_role_session_holders;
drop trigger check_states_owe_ci_role_holders_update on issue_role_session_holders;
drop trigger check_states_owe_ci_role_holders_insert on issue_role_session_holders;
drop function check_states_owe_ci_role_holders();

create or replace function merge_window_workflow_rows() returns trigger language plpgsql as $$
begin
    if new.kind = 'plan' or new.kind = 'step' and (
        new.attributes ->> 'role' = 'acceptance' or
        old.attributes ->> 'pull_request' is null and new.attributes ->> 'pull_request' is not null
    ) then
        perform merge_window_dispatch_rows(array[new.attributes ->> 'issue'], 'result', new.id, clock_timestamp());
    end if;
    return null;
end $$;

drop function check_states_owe_ci_attesters(text[]);
