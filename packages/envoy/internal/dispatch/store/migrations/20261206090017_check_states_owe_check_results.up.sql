-- 20261206090017_check_states_owe_check_results.up.sql
--
-- A role's result, whichever build or route records it, marks the check states of its check's
-- issue owed (check_states_owe_result, 20261206090012_check_states). Its own migration, so the
-- transaction holds check_results' SHARE ROW EXCLUSIVE alone, for the catalog write, which the
-- census admits as catalog-only. The census answers 0.
create trigger check_states_owe_check_results after insert on check_results
  for each row execute function check_states_owe_result();
