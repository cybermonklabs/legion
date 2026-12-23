-- 20261221232046_check_states_owe_project_approval_requirement.up.sql
--
-- Switching between live and approved Verification can change a pull request's check states
-- without any change to its head or documents. Mark the issues with existing
-- sets as well as those with open heads or links. Only the new settler clears
-- the durable stamp in check_state_serials.
create function check_states_owe_project_approval_requirement() returns trigger language plpgsql as $$
declare
  owed text;
begin
  for owed in
    insert into check_state_serials (issue_key, serial, basis_owed)
      select i.key, 0, pg_current_xact_id()
      from issues i where i.project_key = new.key and (
        exists (select 1 from check_state_sets s where s.issue_key = i.key) or
        exists (select 1 from pull_request_heads h where h.issue_key = i.key and h.state = 'open') or
        exists (select 1 from issue_external_links l where l.issue_key = i.key
          and l.url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$')
      )
      order by i.key
      on conflict (issue_key) do update set basis_owed = excluded.basis_owed
      returning issue_key
  loop
    perform check_states_owe(owed);
  end loop;
  return null;
end $$;

-- A different list that still requires approval does not change the basis.
create trigger check_states_owe_project_approval_requirement after update of gated_steps on projects
  for each row when (
    (cardinality(old.gated_steps) > 0) <> (cardinality(new.gated_steps) > 0)
  )
  execute function check_states_owe_project_approval_requirement();
