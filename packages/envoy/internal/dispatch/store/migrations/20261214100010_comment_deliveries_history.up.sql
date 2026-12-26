-- 20261214100010_comment_deliveries_history.up.sql
--
-- The typed history of the comment_deliveries shadow: one row for each event that asof's
-- commentDeliveriesShadow reads, which it reads in place of the events' payloads: the receipts that
-- date an attempt (comment.delivery) and the creating events of the replies that answer one
-- (comment.created, comment.answered). Migration 20261214100110's trigger on events writes the row
-- of each event appended from its commit on, in the event's own transaction, and the background
-- fill, store.RunHistoryFills, writes the rows of the events stored before it, with its progress
-- row in 20261218191519.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut) and type. event_seq is the event's own seq, kept beside the
--       id the shadow orders by.
--   issue_key, artifact_id  the event's owner, the comment's issue or document, which a receipt is
--       read under (ownedBy).
--   comment_id  the comment the event names: a receipt's comment_id, the comment whose mention it
--       settles, or a creating event's id, the reply it creates; null where it is not a uuid in
--       lower-case hyphenated form, as 20261214100110's trigger reads it.
--   target, attempt, delivery, session_id, state, error, reply_id, duplicate  a receipt's members,
--       as its payload holds them, null where a member is absent or no value of its type, and
--       attempt null too where its text is no integer in plain form (a '+', a leading zero or
--       '-0'); null on a creating event, whose payload the shadow reads only the id of
--       (comment_id).
--
-- The index serves each read of one comment's rows, an attempt's receipts and a reply's creating
-- event, by the comment's id in event order.
--
-- No foreign key: a key to events would lock events at each insert of a history row and refuse
-- nothing a writer could get wrong, since each row is a copy of its event. The unique key on
-- event_id makes the trigger's rows and the fill's one to one, whatever their times.
--
-- The release before names this table nowhere, and its appends write rows here only through
-- 20261214100110's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.comment_deliveries_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    issue_key text,
    artifact_id uuid,
    comment_id uuid,
    target text,
    -- comment_deliveries.attempt, which this is compared with, is integer.
    -- squawk-ignore prefer-bigint-over-int
    attempt integer,
    delivery text,
    session_id text,
    state text,
    error text,
    reply_id uuid,
    duplicate boolean,
    constraint comment_deliveries_history_event_id_key unique (event_id)
);

create index comment_deliveries_history_comment on public.comment_deliveries_history (comment_id, event_id desc) include (created_at, kind);
