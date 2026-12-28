-- The rows about a pull request take their targets from its item, so a change of this table no longer reaches them.
set local lock_timeout = '3s';
drop trigger zz_row_security_propagate on public.delivery_pull_requests;
drop function public.delivery_pull_requests_row_security_propagate();
