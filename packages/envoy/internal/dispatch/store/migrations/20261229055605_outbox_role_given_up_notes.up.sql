-- 20261229055605_outbox_role_given_up_notes.up.sql
--
-- The stretches of roles' kept lanes that Envoy gave up unread, which the outbox tells each role's
-- live holder of (internal/dispatch/outbox/role_given_up_notes.go). The outbox reads each
-- given-up notice from Dispatch's durable on the kept-notices stream (bus.KeptLaneGivenUp) and
-- writes one row per stretch, unique by the stream that holds the role's kept lanes
-- (bus.StreamIDMetadataKey), the role, the lane's keep time ('' for the role's default lane) and
-- the stretch's sequences, so a notice the durable delivers again writes no second row. reason is
-- the notice's reason (bus.KeptGivenUpBelowFloor, BelowBase or Missing), which the message to the
-- holder words: a stretch below the read floor lay too far back to read, and any other may have
-- held copies or none. from_at and through_at are the store times of the messages at the
-- stretch's ends when the stream still held them, and forward_unconfirmed is set when a forward to
-- the holder of a copy in the stretch began and no walk confirmed it. replaced_stream is set on a
-- notice of a stream identity that no longer holds the role's kept lanes, written before that
-- stream was replaced: its copies went with the stream, so it carries no store times, and the
-- holder's message says so. The outbox posts one direct message to the role's live holder naming
-- every unposted stretch of the role and writes holder,
-- posted_at and message_id; with no live holder, next_attempt_at and attempt_count are the wait,
-- doubling from 30 s to at most 10 min, and a post's backoff. A row unposted for 72 hours
-- (outbox.GivenUpNoteLife) leaves the due query and is deleted, counted and logged.
--
-- The partial index holds the unposted rows alone, in the order a pass reads them.
--
-- One new table and its index: no existing row is read or rewritten, and the release before this
-- one neither reads nor writes the table, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`).
--
-- Before rolling back past `20261229055605_outbox_role_given_up_notes`, run this query and roll
-- back only when it answers `0`, or let the outbox post first:
--
--     select count(*) from outbox_role_given_up_notes where posted_at is null;
--
-- The release before this one posts no such message: an unposted row is a stretch no holder is
-- told of.
create table outbox_role_given_up_notes (
    id bigint generated always as identity primary key,
    stream_id text not null,
    role text not null,
    keep_for text not null default '',
    reason text not null,
    from_sequence bigint not null,
    through_sequence bigint not null,
    from_at timestamptz,
    through_at timestamptz,
    forward_unconfirmed boolean not null default false,
    replaced_stream boolean not null default false,
    noted_at timestamptz not null default now(),
    holder text,
    posted_at timestamptz,
    message_id uuid,
    next_attempt_at timestamptz,
    attempt_count bigint not null default 0,
    unique (stream_id, role, keep_for, from_sequence, through_sequence),
    check ((posted_at is null) = (message_id is null))
);

create index outbox_role_given_up_notes_unposted on outbox_role_given_up_notes (role, noted_at) where posted_at is null;

-- The read role dispatch_reader reads only the columns a migration grants it
-- (20261224052013_dispatch_reader_columns.up.sql). None of these columns holds a credential, a key,
-- a token or its hash, so each is granted here. This migration is numbered after that one, so in a
-- fresh database its grant comes after that migration's revoke.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (attempt_count, forward_unconfirmed, from_at, from_sequence, holder, id, keep_for,
    message_id, next_attempt_at, noted_at, posted_at, reason, replaced_stream, role, stream_id,
    through_at, through_sequence) on public.outbox_role_given_up_notes to dispatch_reader;
end
$$;
