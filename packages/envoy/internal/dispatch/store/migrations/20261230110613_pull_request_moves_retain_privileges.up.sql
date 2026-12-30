-- Keep the retained-move trigger callable through its table and remove the default PUBLIC grant.
revoke execute on function public.pull_request_moves_retain() from public;
