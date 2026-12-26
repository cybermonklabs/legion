-- 20261214100011_message_deliveries_history.up.sql
--
-- The typed history of the message_deliveries shadow: one row for each receipt (message.delivery)
-- that asof's messageDeliveriesShadow reads, which it reads in place of the events' payloads.
-- Migration 20261214100111's trigger on events writes the row of each event appended from its
-- commit on, in the event's own transaction, and the background fill, store.RunHistoryFills, writes
-- the rows of the events stored before it, with its progress row in 20261218191520.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut) and type. event_seq is the event's own seq, which the
--       shadow reads: a direct message's receipt is an event of no owner, seq 0.
--   issue_key, artifact_id, project_key  the event's owner as the event names it.
--   message_id, attempt, delivery, session_id, state, error, duplicate  the receipt's members, as
--       its payload holds them, null where a member is absent or no value of its type, message_id
--       null too where it is not a uuid in lower-case hyphenated form, and attempt where its text
--       is no integer in plain form (a '+', a leading zero or '-0'), as 20261214100111's trigger
--       reads them.
--
-- The index serves each read of one message's receipts, by its id in event order.
--
-- No foreign key: a key to events would lock events at each insert of a history row and refuse
-- nothing a writer could get wrong, since each row is a copy of its event. The unique key on
-- event_id makes the trigger's rows and the fill's one to one, whatever their times.
--
-- The release before names this table nowhere, and its appends write rows here only through
-- 20261214100111's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.message_deliveries_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    issue_key text,
    artifact_id uuid,
    project_key text,
    message_id uuid,
    -- message_deliveries.attempt, which this is compared with, is integer.
    -- squawk-ignore prefer-bigint-over-int
    attempt integer,
    delivery text,
    session_id text,
    state text,
    error text,
    duplicate boolean,
    constraint message_deliveries_history_event_id_key unique (event_id)
);

create index message_deliveries_history_message on public.message_deliveries_history (message_id, event_id desc) include (created_at);
