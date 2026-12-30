set local lock_timeout = '3s';
drop trigger if exists pull_request_heads_credit_origin_follow on public.pull_request_heads;
drop function if exists public.pull_request_heads_credit_origin_follow();
alter table public.pull_request_heads drop column if exists credit_origin;
