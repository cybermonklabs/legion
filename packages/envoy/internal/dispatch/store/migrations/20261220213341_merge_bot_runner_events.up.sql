-- A runner event's effects, identity and the durable's position commit together. Older
-- Dispatch versions ignore these tables and continue to use their existing event readers. The
-- position is a sequence of the stream whose identity (bus.StreamIDMetadataKey) stream_id is, so a
-- stream created again, which numbers its messages from 1, is read from its start.
create table merge_bot_runner_event_positions (
    durable text primary key,
    stream_sequence bigint not null,
    stream_id text not null,
    constraint merge_bot_runner_event_positions_sequence check (stream_sequence >= 0)
);

create table merge_bot_runner_events (
    run_id text not null,
    event text not null,
    primary key (run_id, event)
);

-- A runner event whose apply failed in its decode or a handler as often as the consumer's bound is
-- parked here, named by its stream's identity and its sequence there (a stream created again
-- numbers its messages from 1), with its subject, its payload, its delivery count, its last error
-- and the time, and the durable's position moves past it in the same transaction, so one event that
-- never applies does not hold the events behind it. A replay removes its row.
create table merge_bot_runner_events_parked (
    stream_id text not null,
    stream_sequence bigint not null,
    subject text not null,
    payload bytea not null,
    last_error text not null,
    deliveries bigint not null,
    parked_at timestamptz not null default now(),
    primary key (stream_id, stream_sequence),
    constraint merge_bot_runner_events_parked_sequence check (stream_sequence > 0),
    constraint merge_bot_runner_events_parked_deliveries check (deliveries > 0)
);

-- The failed applies, in an event's decode or a handler, of the one message the durable has in
-- flight (MaxAckPending 1), counted in one row per durable that every Dispatch replica's reader
-- shares, so they park at one bound together; another sequence or stream starts the count again.
create table merge_bot_runner_event_failures (
    durable text primary key,
    stream_id text not null,
    stream_sequence bigint not null,
    failures integer not null,
    constraint merge_bot_runner_event_failures_count check (failures > 0)
);
