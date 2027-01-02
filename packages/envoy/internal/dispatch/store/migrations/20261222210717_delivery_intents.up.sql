-- replaces: 20261222210717_delivery_intents.up.sql sha256:37602bacb29394ea76d96e9220f9d3fcc0a71125ce0c564fddf9a96f10b1d039
set local lock_timeout = '500ms';

create table delivery_intents (
    id uuid primary key default gen_random_uuid(),
    post_kind text not null check (post_kind in ('comment', 'message', 'broadcast')),
    post_id uuid not null,
    target text not null,
    attempt bigint not null,
    event_id bigint,
    event_owner text,
    event_seq bigint,
    addressee text not null,
    reason text not null check (reason in ('mention', 'direct', 'broadcast')),
    delivery text not null,
    connected_only boolean not null default false,
    dedupe_id text not null,
    state text not null default 'pending' check (state in ('pending', 'sent', 'queued', 'kept', 'failed', 'refused')),
    attempt_count bigint not null default 0,
    next_attempt_at timestamptz,
    claimed_at timestamptz,
    first_tried_at timestamptz,
    last_error text,
    created_at timestamptz not null default now(),
    settled_at timestamptz,
    receipt_event_id bigint
);

create unique index delivery_intents_attempt on delivery_intents (post_kind, post_id, target, attempt);

create index delivery_intents_dedupe_id on delivery_intents (dedupe_id);

create index delivery_intents_pending on delivery_intents (next_attempt_at) where state = 'pending';

create index delivery_intents_event_id on delivery_intents (event_id);

create function delivery_intents_notify() returns trigger language plpgsql as $$
begin
    perform pg_notify('dispatch_delivery_intents', '');
    return null;
end $$;

create trigger delivery_intents_notify
    after insert on delivery_intents
    for each statement execute function delivery_intents_notify();

alter table comment_mentions add column added_at timestamptz;

alter table comment_deliveries add column requested_by jsonb;
