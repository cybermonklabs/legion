-- merge_window_current_file_lists reads its tables with the rights of the role that asks. LOCK TABLE on a view also locks
-- its tables, so this file waits for the view alone.
set local lock_timeout = '3s';
alter view public.merge_window_current_file_lists set (security_invoker = true);
