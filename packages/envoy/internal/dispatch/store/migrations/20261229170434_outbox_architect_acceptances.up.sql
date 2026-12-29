-- Record each accepted architect copy before acknowledging it to JetStream.
create table public.outbox_architect_acceptances (
    stream_id text not null,
    stream_sequence bigint not null,
    event_id bigint not null references public.events(id) on delete cascade,
    subject text not null,
    message_id text not null,
    accepted_at timestamptz not null default now(),
    primary key (stream_id, stream_sequence)
);

create index outbox_architect_acceptances_event on public.outbox_architect_acceptances (event_id);

alter table public.outbox_architect_returns
    add column retry_reason text check (retry_reason in ('scope', 'missing_epoch'));

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (stream_id, stream_sequence, event_id, subject, message_id, accepted_at)
            on public.outbox_architect_acceptances to dispatch_reader;
        grant select (retry_reason) on public.outbox_architect_returns to dispatch_reader;
    end if;
end;
$$;

select pg_notify('dispatch_events', 'outbox_architect_returns');
