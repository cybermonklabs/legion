-- 20261225020023_outbox_role_given_up_notes.up.sql
--
-- The stretches of roles' kept lanes that Envoy gave up unread, and the stretches of the stream
-- whose notices Dispatch's outbox passed unread, which the outbox tells each role's holder of
-- (internal/dispatch/outbox/role_given_up_notes.go).
--
-- outbox_kept_given_up_cursor is its one row: where the outbox's read of the listeners' given-up
-- notices (notifications.envoy.kept.given-up.<role>, bus.KeptLaneGivenUp) goes on from, and the
-- identity of the stream that sequence counts in (bus.StreamIDMetadataKey), as
-- outbox_kept_expiry_cursor is for the expiry notices.
--
-- Both cursors take stands_sequence and stands_at: a message the read passed and its store time,
-- written with each move of the cursor. A stream restored under the same identity numbers its
-- messages again from a lower sequence, so a cursor whose message no longer stands at
-- stands_sequence with that store time, or that lies past the stream's last sequence, is set back
-- to the stream's start as a cursor of another stream is. The release before this one writes
-- outbox_kept_expiry_cursor without them, and the pair names its own sequence, so a cursor such a
-- write moved past it is still checked at the message the pair names.
--
-- outbox_role_given_up_notes holds one row per stretch the role's holder is told of, unique by the
-- stream, the kind, the sequence of the notice that names the stretch (for a stretch the outbox
-- passed unread, the stretch's last sequence) and the role. kind given_up is a stretch of the
-- role's kept lane of keep_for ('' for the role's default lane) that a listener's drain gave up:
-- from_sequence through through_sequence, from_at and through_at the store times of the messages
-- there when the stream still held them as the outbox read the notice, and forward_unconfirmed
-- when a forward to the holder of a copy in the stretch began and no walk confirmed it. kind
-- expiry_unread and given_up_unread is a stretch of the stream the outbox did not read for the
-- expiry or given-up notices because it lies below the read floor, noted for each role the stream
-- holds such notices of at or past the stretch's start. The outbox posts one direct message to the
-- role's live holder naming every unposted stretch of the role, writes holder, posted_at and
-- message_id, and waits for a live holder otherwise; next_attempt_at and attempt_count are that
-- wait and the post's backoff.
--
-- The partial index holds the unposted rows alone, in the order a pass reads them.
--
-- Two new tables, an index, and two nullable columns added to outbox_kept_expiry_cursor, a table
-- of one row: no existing row is read or rewritten, the add takes its table's lock only for the
-- catalogue change, and the release before this one neither reads nor writes the new tables or
-- columns, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`).
--
-- Before rolling back past `20261225020023_outbox_role_given_up_notes`, run this query and roll
-- back only when it answers `0`, or let the outbox post first:
--
--     select count(*) from outbox_role_given_up_notes where posted_at is null;
--
-- The release before this one posts no such message: an unposted row is a stretch no holder is
-- told of.
create table outbox_kept_given_up_cursor (
    id boolean primary key default true check (id),
    sequence bigint not null,
    stream_id text not null,
    stands_sequence bigint,
    stands_at timestamptz
);

alter table outbox_kept_expiry_cursor add column stands_sequence bigint, add column stands_at timestamptz;

create table outbox_role_given_up_notes (
    id bigint generated always as identity primary key,
    stream_id text not null,
    kind text not null check (kind in ('given_up', 'expiry_unread', 'given_up_unread')),
    notice_sequence bigint not null,
    role text not null,
    keep_for text not null default '',
    from_sequence bigint not null,
    through_sequence bigint not null,
    from_at timestamptz,
    through_at timestamptz,
    forward_unconfirmed boolean not null default false,
    noted_at timestamptz not null default now(),
    holder text,
    posted_at timestamptz,
    message_id uuid,
    next_attempt_at timestamptz,
    attempt_count bigint not null default 0,
    unique (stream_id, kind, notice_sequence, role),
    check ((posted_at is null) = (message_id is null))
);

create index outbox_role_given_up_notes_unposted on outbox_role_given_up_notes (role, noted_at) where posted_at is null;
