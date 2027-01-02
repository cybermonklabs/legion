-- An assigned launch can distinguish the exact signed pull observation from a provider read.
set local lock_timeout = '3s';

alter table pull_request_heads add column signed_launch_observation jsonb;

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (signed_launch_observation) on public.pull_request_heads to dispatch_reader;
    end if;
end $$;
