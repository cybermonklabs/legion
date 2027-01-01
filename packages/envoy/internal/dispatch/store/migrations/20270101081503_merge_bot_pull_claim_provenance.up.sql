-- A claim without observed provider ids remains a queue classification.
set local lock_timeout = '3s';

alter table merge_bot_pull_request_claims
    add column verified_pull_repository_id bigint,
    add column verified_pull_request_id bigint;

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (verified_pull_repository_id, verified_pull_request_id)
            on public.merge_bot_pull_request_claims to dispatch_reader;
    end if;
end $$;
