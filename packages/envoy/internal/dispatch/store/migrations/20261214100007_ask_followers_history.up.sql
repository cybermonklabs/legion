-- 20261214100007_ask_followers_history.up.sql
--
-- The typed history of the ask_followers shadow: one row for each event that asof's
-- askFollowersShadow reads, which it reads in place of the events' payloads. Migration
-- 20261214100107's trigger on events writes the row of each event appended from its commit on, in
-- the event's own transaction, and the background fill, store.RunHistoryFills, writes the rows of
-- the events stored before it, with its progress row in 20261218191516.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut, which a follow's since is) and type. The shadow orders a
--       session's follows and unfollows by event_id.
--   item_id, author_kind, author_id  of an ask.opened, or of a comment.created or comment.answered:
--       the id its payload names (the ask's, or the reply's), by which the shadow reads it, and the
--       kind and the id of its payload's author, who follows where that is a session.
--   ask_id, session_id  of an ask.follower_added or ask.follower_removed: the ask and the session
--       its payload names.
-- item_id and ask_id are text, as the shadow compares them, because no write checks that a
-- payload's id is a uuid.
--
-- The indexes serve the shadow's reads, as events_ask_state, events_comment_state and
-- events_ask_follower served them: an ask's opening and the first creating event of each reply in
-- its thread by the id their payload names, and the ask's follows and unfollows by its id.
--
-- No foreign key: a key to events would lock events at each insert of a history row and refuse
-- nothing a writer could get wrong, since each row is a copy of its event. The unique key on
-- event_id makes the trigger's rows and the fill's one to one, whatever their times.
--
-- The release before names this table nowhere, and its appends write rows here only through
-- 20261214100107's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.ask_followers_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    item_id text,
    author_kind text,
    author_id text,
    ask_id text,
    session_id text,
    constraint ask_followers_history_event_id_key unique (event_id)
);

create index ask_followers_history_item on public.ask_followers_history (item_id, event_id) include (created_at)
    where item_id is not null;

create index ask_followers_history_ask on public.ask_followers_history (ask_id, event_id) include (created_at)
    where ask_id is not null;
