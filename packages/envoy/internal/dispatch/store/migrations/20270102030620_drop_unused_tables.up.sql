-- Drops four tables that no release from the rollback floor on reads or writes: the progress of a finished job, and what
-- the merge window kept of code owners and of the reads of file lists.
--
-- Nothing else locks them, so the wait for each lock ends at once. No foreign key reaches another table.
--
-- No .down.sql: no release at or above the rollback floor names these tables.
set local lock_timeout = '500ms';

-- legion-envoy-v92.0.0 stopped using task_run_starts_fill_unreadable.
-- squawk-ignore ban-drop-table
drop table public.task_run_starts_fill_unreadable;

-- legion-envoy-v92.0.0 stopped using merge_window_code_owners.
-- squawk-ignore ban-drop-table
drop table public.merge_window_code_owners;

-- legion-envoy-v92.0.0 stopped using merge_window_file_bootstrap_budget.
-- squawk-ignore ban-drop-table
drop table public.merge_window_file_bootstrap_budget;

-- legion-envoy-v92.0.0 stopped using merge_window_file_failures.
-- squawk-ignore ban-drop-table
drop table public.merge_window_file_failures;
