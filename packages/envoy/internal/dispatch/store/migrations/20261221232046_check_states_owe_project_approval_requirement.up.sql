-- 20261221232046_check_states_owe_project_approval_requirement.up.sql
--
-- Switching between live and approved Verification can change a pull request's check states
-- without any change to its head or documents. Use the same marks as a change of the project's
-- default repository. A different list that still requires approval does not change the basis.
create trigger check_states_owe_project_approval_requirement after update of gated_steps on projects
  for each row when (
    (cardinality(old.gated_steps) > 0) <> (cardinality(new.gated_steps) > 0)
  )
  execute function check_states_owe_project();
