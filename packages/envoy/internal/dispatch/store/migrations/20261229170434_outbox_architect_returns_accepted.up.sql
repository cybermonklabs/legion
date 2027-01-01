-- Hold each architect copy's return, or its acceptance before the JetStream acknowledgement, in one row of outbox_architect_returns.
alter table public.outbox_architect_returns
    add column retry_reason text check (retry_reason in ('scope', 'missing_epoch')),
    add column accepted_at timestamptz,
    add column message_id text,
    alter column returned_at drop default,
    alter column returned_at drop not null,
    add constraint outbox_architect_returns_one_end check (num_nonnulls(returned_at, accepted_at) = 1),
    add constraint outbox_architect_returns_accepted check (accepted_at is null
        or (message_id is not null and not handover and retry_reason is null and processed_at is null)),
    add constraint outbox_architect_returns_returned check (returned_at is null or message_id is null);

drop index public.outbox_architect_returns_pending;

create index outbox_architect_returns_pending
    on public.outbox_architect_returns (returned_at, stream_id, stream_sequence)
    where processed_at is null and returned_at is not null;

create or replace trigger outbox_architect_returns_notify after insert or update of handover on public.outbox_architect_returns
    for each row when (new.returned_at is not null) execute function public.outbox_architect_returns_notify();

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (retry_reason, accepted_at, message_id) on public.outbox_architect_returns to dispatch_reader;
    end if;
end;
$$;

select pg_notify('dispatch_events', 'outbox_architect_returns');
