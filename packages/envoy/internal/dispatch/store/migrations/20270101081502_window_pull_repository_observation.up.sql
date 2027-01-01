-- Keep the queue's carried cross_repository value separate from the provider
-- observation used to prove where the exact opening pull's head lives.
set local lock_timeout = '3s';

alter table pull_request_window_facts
    add column verified_cross_repository boolean,
    add column verified_pull_repository_id bigint,
    add column verified_pull_request_id bigint,
    add column verified_repository_head_sha text,
    add column verified_repository_event_at timestamptz,
    add column verified_repository_received_at timestamptz;

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (verified_cross_repository, verified_pull_repository_id, verified_pull_request_id,
                      verified_repository_head_sha, verified_repository_event_at, verified_repository_received_at)
            on public.pull_request_window_facts to dispatch_reader;
    end if;
end $$;
