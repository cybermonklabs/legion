-- Run after stopping builds that use the architect return queue, in one transaction.
-- Wait for the publisher to settle each returned event before dropping its routing records.
lock table public.outbox_architect_returns in access exclusive mode;

do $$
begin
    if exists (
        select 1 from public.outbox_architect_returns r
        join public.events e on e.id = r.event_id
        where r.processed_at is null or e.published_at is null
    ) then
        raise exception 'architect returns are still pending' using errcode = '55000';
    end if;
end
$$;

drop table public.outbox_architect_returns;
drop function public.outbox_architect_returns_notify();
delete from public.schema_migrations where version = 20261229160927;
