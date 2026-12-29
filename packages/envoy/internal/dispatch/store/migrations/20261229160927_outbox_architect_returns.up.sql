-- Keep a returned architect copy until the publisher reopens its original event.
create table public.outbox_architect_returns (
    stream_id text not null,
    stream_sequence bigint not null,
    event_id bigint not null references public.events(id) on delete cascade,
    subject text not null,
    handover boolean not null default false,
    returned_at timestamptz not null default now(),
    processed_at timestamptz,
    primary key (stream_id, stream_sequence)
);

create index outbox_architect_returns_pending
    on public.outbox_architect_returns (returned_at, stream_id, stream_sequence)
    where processed_at is null;

create index outbox_architect_returns_event on public.outbox_architect_returns (event_id);

create function public.outbox_architect_returns_notify() returns trigger
language plpgsql as $$
begin
    perform pg_notify('dispatch_events', 'outbox_architect_returns');
    return null;
end
$$;

create trigger outbox_architect_returns_notify after insert or update of handover on public.outbox_architect_returns
    for each row execute function public.outbox_architect_returns_notify();

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (stream_id, stream_sequence, event_id, subject, handover, returned_at, processed_at)
            on public.outbox_architect_returns to dispatch_reader;
    end if;
end
$$;
