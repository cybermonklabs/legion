-- 20261214100006_asks_history.up.sql
--
-- The typed history of the asks shadow: one row for each event that asof's asksShadow reads, which
-- it reads in place of the events' payloads. Migration 20261214100106's trigger on events writes
-- the row of each event appended from its commit on, in the event's own transaction, and the
-- background fill, store.RunHistoryFills, writes the rows of the events stored before it, with its
-- progress row in 20261218191515.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut) and type. The shadow orders an ask's events by event_id.
--   item_id  the id the payload names (payload->>'id'), by which the shadow reads each event: the
--       ask's for an ask state event, the reply's for a comment.created or comment.answered. It is
--       text, as the shadow compares it, because no write checks that a payload's id is a uuid.
--   question .. asked_of_at  the ask as an ask state event's payload left it, each member as the
--       shadow reads it, before the defaults the shadow lays over a member an older payload lacks;
--       a member whose text its column's type cannot read, or a time that a cast resolves when it
--       runs (now, today, tomorrow, yesterday), is null. Null for a reply's creating event, whose
--       payload the shadow reads only the id of.
--
-- The indexes serve the shadow's two reads, as events_ask_state and events_comment_state served
-- them: an ask's newest state event at the cut and its newest hand-back, and the first creating
-- event of each reply in the ask's thread.
--
-- No foreign key: a key to events would lock events at each insert of a history row and refuse
-- nothing a writer could get wrong, since each row is a copy of its event. The unique key on
-- event_id makes the trigger's rows and the fill's one to one, whatever their times.
--
-- The release before names this table nowhere, and its appends write rows here only through
-- 20261214100106's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.asks_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    item_id text not null,
    question text,
    options jsonb,
    multiple boolean,
    urgency text,
    anchor jsonb,
    state text,
    answer jsonb,
    resolution jsonb,
    edited_at timestamptz,
    approval jsonb,
    block_id text,
    block_artifact_id uuid,
    asked_of text,
    asked_of_by text,
    asked_of_at timestamptz,
    constraint asks_history_event_id_key unique (event_id)
);

create index asks_history_state on public.asks_history (item_id, event_id desc) include (created_at)
    where kind in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed');

create index asks_history_created on public.asks_history (item_id, event_id) include (created_at)
    where kind in ('comment.created', 'comment.answered');
