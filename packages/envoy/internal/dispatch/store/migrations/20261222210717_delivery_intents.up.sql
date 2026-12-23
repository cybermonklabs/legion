-- 20261222210717_delivery_intents.up.sql
--
-- delivery_intents holds one row per delivery of a post to an addressee, relayed by the outbox
-- after its commit: comment mentions (at create and on an edit that adds a mention), direct
-- messages to a session or a role, broadcast copies, and Retries of a mention or of a message.
-- The write commits it in its own transaction beside the attempt row; a create or an edit names
-- the event it appends, and a Retry names the post's creating event. For a pending attempt
-- an older build left with no intent, the outbox's adoption writes it (outbox/intents_adoption.go).
--
-- post_kind, post_id, target and attempt name the attempt row the intent settles
-- (comment_deliveries by comment, target and attempt; message_deliveries by message and attempt),
-- keyed uniquely so each attempt has at most one intent. dedupe_id is the idempotency key the send
-- carries (not unique, since a Retry repeats its mention's or message-and-mode's key). event_id,
-- event_owner and event_seq carry the ordering key of the post's event. event_id is null, and
-- event_seq 0, where no event is found: for an attempt an older build left whose event the
-- adoption does not find (event_owner is null too), and for a message Retry whose creating event
-- is not stored (loadMessageFirstEvent). claimed_at mirrors the attempt
-- row's claim while the relay holds it, keeping older builds' senders off the attempt during a
-- rolling update, and first_tried_at dates the relay's first try of the intent, which the
-- listener take-over window is counted from. receipt_event_id is the comment.delivery or
-- message.delivery event the relay's settle appended for the attempt, null where it appended none;
-- a request waiting for the relay's outcome names it among the events its write reached its
-- audience through (write_recipients).
-- delivery_intents_event_id lets a batch read the intents of the events it holds, and
-- delivery_intents_pending on next_attempt_at where state is pending lets the intent pass read
-- the intents due now.
--
-- A statement trigger after insert notifies dispatch_delivery_intents so the outbox's holder wakes
-- for an intent committed with no new event (a Retry, an adoption), as migration 0107 wakes it for
-- events.
--
-- comment_mentions.added_at dates a mention added by an edit (null for a mention written with its
-- comment), so past-time reads (asof) keep only mentions present at the cut. It is nullable with
-- no default, a catalog-only change.
--
-- comment_deliveries.requested_by is the actor whose Retry opened the attempt or last resumed it.
-- The relay names it as the actor of the attempt's comment.delivery receipt and of its graph
-- write, and names the comment's author where it is null - an attempt the comment's create or
-- edit opened, or an older build's.
-- It is nullable with no default, a catalog-only change.
--
-- Expand only: one new table with its indexes, its trigger and the trigger's function, and two
-- nullable columns with no default, on comment_mentions and comment_deliveries. The release before
-- this one neither reads nor writes delivery_intents, comment_mentions.added_at or
-- comment_deliveries.requested_by (internal/dispatch/store/README.md, "Rolling releases"). This
-- migration refuses and rewrites no row.
--
-- The two alters take ACCESS EXCLUSIVE on comment_mentions and then on comment_deliveries in one
-- transaction, so the second waits while the first is held, and every read of comment_mentions
-- waits behind it. Half a second, shorter than deadlock_timeout, makes this migration give up
-- first, as 0066 does: the attempt gives up with 55P03, applying nothing, and the writes it waited
-- behind finish. The runner's next attempt (pgmigrate.RetryLockTimeouts) applies it; once the
-- run's retry budget is spent, the run fails, and the next boot with DISPATCH_MIGRATE_STEP off or
-- the next `envoy-dispatch migrate` with it on applies it.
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
