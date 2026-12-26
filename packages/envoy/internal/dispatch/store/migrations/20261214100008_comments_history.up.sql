-- 20261214100008_comments_history.up.sql
--
-- The typed history of the comments shadow: one row for each event that asof's commentsShadow
-- reads, the comment's state events, which it reads in place of the events' payloads and of
-- post_body_history. Migration 20261214100108's trigger on events writes the row of each event
-- appended from its commit on, in the event's own transaction, and the background fill,
-- store.RunHistoryFills, writes the rows of the events stored before it, with its progress row in
-- 20261218191517.
--   event_id, event_seq, created_at, kind  the event's id, seq, created_at (its transaction's
--       now(), the clock of every cut) and type. event_seq is the event's own seq, kept beside the
--       id the shadow orders by.
--   issue_key, artifact_id  the event's owner, the comment's issue or document.
--   comment_id  the payload's id, the comment the event carries; null where it is not a uuid in
--       lower-case hyphenated form, as 20261214100108's trigger reads it.
--   anchor, resolved, suggestion, resolved_by, resolved_at, edited_at  the payload's members the
--       shadow answers, as the payload holds them, null where a member is absent or no value of
--       its type, or, for resolved_at and edited_at, a time that a cast resolves when it runs (now,
--       today, tomorrow, yesterday).
--   body_truncated  the payload's body_truncated: its body is the first part of the comment's.
--   payload_body  the payload's body, which the shadow answers for an edit made before
--       post_body_history began.
--   body  the whole body the event left: the comment's row as the event's insert finds it, or, for
--       an event stored before the trigger, where the shadow finds it (the row, else the
--       post_body_history row the next edit or delete kept, else the payload's), '' where no
--       record holds it (reason T).
--   replaced_body, replaced_edited_at, replaced_id  a copy of the post_body_history row (its body,
--       edited_at and id) that an edit or a delete kept of the body it replaced; null on every
--       other event.
--
-- The index serves each read of one comment's rows, by its id in event order, as
-- events_comment_state served the shadow's reads of its events.
--
-- No foreign key: a key to events would lock events at each insert of a history row and refuse
-- nothing a writer could get wrong, since each row is a copy of its event. The unique key on
-- event_id makes the trigger's rows and the fill's one to one, whatever their times.
--
-- The release before names this table nowhere, and its appends write rows here only through
-- 20261214100108's trigger, as this release's do, so the two builds run over it together, and
-- rolling back past it is an image rollback alone, which leaves the table and its rows in place.
create table public.comments_history (
    event_id bigint not null,
    -- events.seq, which this copies, is integer.
    -- squawk-ignore prefer-bigint-over-int
    event_seq integer not null,
    created_at timestamptz not null,
    kind text not null,
    issue_key text,
    artifact_id uuid,
    comment_id uuid,
    anchor jsonb,
    resolved boolean,
    suggestion jsonb,
    resolved_by jsonb,
    resolved_at timestamptz,
    edited_at timestamptz,
    body_truncated boolean not null,
    payload_body text,
    body text not null,
    replaced_body text,
    replaced_edited_at timestamptz,
    replaced_id bigint,
    constraint comments_history_event_id_key unique (event_id)
);

create index comments_history_comment on public.comments_history (comment_id, event_id desc) include (created_at, kind);
