-- ci_repair_needs reads its tables with the rights of the role that asks. LOCK TABLE on a view also locks
-- its tables, so this file waits for the view alone.
set local lock_timeout = '3s';
alter view public.ci_repair_needs set (security_invoker = true);
