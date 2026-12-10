-- 20261206090018_check_states_owe_check_result_retractions.up.sql
--
-- A retraction of a role's result marks the check states of the result's check's issue owed
-- (check_states_owe_retraction, 20261206090012_check_states). Its own migration, so the
-- transaction holds check_result_retractions' SHARE ROW EXCLUSIVE alone, for the catalog write,
-- which the census admits as catalog-only. The census answers 0.
create trigger check_states_owe_check_result_retractions after insert on check_result_retractions
  for each row execute function check_states_owe_retraction();
