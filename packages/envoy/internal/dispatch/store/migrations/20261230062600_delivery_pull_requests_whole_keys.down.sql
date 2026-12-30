set local lock_timeout = '3s';
drop trigger if exists delivery_pull_requests_whole_identity_follow on public.delivery_pull_requests;
drop function if exists public.delivery_pull_requests_whole_identity_follow();
drop trigger if exists delivery_pull_requests_whole_keys_follow on public.delivery_pull_requests;
drop function if exists public.delivery_pull_requests_whole_keys_follow();
alter table public.delivery_pull_requests
    drop column if exists attribution_keys_held_repository_id,
    drop column if exists attribution_keys_pull_request_id,
    drop column if exists attribution_keys_repository_id,
    drop column if exists attribution_keys_version,
    drop column if exists attribution_keys_base,
    drop column if exists attribution_keys_head;
