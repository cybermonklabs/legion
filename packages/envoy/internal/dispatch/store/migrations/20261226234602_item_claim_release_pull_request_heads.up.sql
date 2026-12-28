-- The rows about a pull request take their targets from its item, so a change of pull_request_heads no longer reaches them.
set local lock_timeout = '3s';
drop trigger zz_row_security_propagate on public.pull_request_heads;
drop function public.pull_request_heads_row_security_propagate();
