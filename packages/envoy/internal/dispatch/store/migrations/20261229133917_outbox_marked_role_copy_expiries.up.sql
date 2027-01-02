create table public.outbox_marked_role_copy_expiries (
    id bigint generated always as identity primary key,
    source_stream_id text,
    event_id bigint not null,
    role text not null,
    keep_attempt integer not null check (keep_attempt >= 1),
    copy_sequence bigint not null check (copy_sequence > 0),
    dedupe_key text not null,
    kept_at timestamptz not null,
    dropped_at timestamptz not null,
    received_at timestamptz not null default now(),
    next_attempt_at timestamptz,
    attempt_count integer not null default 0,
    settled_at timestamptz,
    outcome text check (outcome in ('kept', 'forwarded', 'skipped', 'carried', 'undelivered')),
    unique nulls not distinct (source_stream_id, event_id, role, keep_attempt, copy_sequence),
    check ((settled_at is null) = (outcome is null))
);

create index outbox_marked_role_copy_expiries_unsettled
    on public.outbox_marked_role_copy_expiries (received_at, id) where settled_at is null;

with moved as (
    delete from public.outbox_role_copy_expiries
    where deferred_for_ordinary_holder and settled_at is null
    returning event_id, role, keep_attempt, copy_sequence, dedupe_key,
        kept_at, dropped_at, received_at, next_attempt_at, attempt_count
)
insert into public.outbox_marked_role_copy_expiries (
    event_id, role, keep_attempt, copy_sequence, dedupe_key,
    kept_at, dropped_at, received_at, next_attempt_at, attempt_count
)
select event_id, role, keep_attempt, copy_sequence, dedupe_key,
    kept_at, dropped_at, received_at, next_attempt_at, attempt_count
from moved;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (id, source_stream_id, event_id, role, keep_attempt, copy_sequence, dedupe_key,
            kept_at, dropped_at, received_at, next_attempt_at, attempt_count, settled_at, outcome)
            on public.outbox_marked_role_copy_expiries to dispatch_reader;
    end if;
end
$$;
