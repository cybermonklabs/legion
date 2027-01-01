-- Who held the role of a post for a role when the relay last tried it, by Dispatch's own read right before
-- the send. holder_at_send is the session, and empty where that read found nobody. It is null where the read had
-- no answer, for a post to no role, and in each row of a build before it. holder_epoch_at_send is the epoch of that
-- session's claim, which Envoy raises each time the role changes its holder, and null where the read told none. A
-- try whose answer was lost keeps both values through the tries after it.
set local lock_timeout = '3s';

alter table public.delivery_intents
    add column holder_at_send text,
    add column holder_epoch_at_send bigint;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (holder_at_send, holder_epoch_at_send) on public.delivery_intents to dispatch_reader;
  end if;
end
$$;
