-- replaces: 20261124134448_outbox_role_copy_expiries.up.sql sha256:36341722f4f3397ac615f083570bdf3a5c3ca5121ee546f7b4001ef220138233
-- replaces: 20261124134448_outbox_role_copy_expiries.up.sql sha256:fc64c734efb02a97d41ac49452b89dc32354ceb02d6b42c5a6bdc91d06d5d15c
-- replaces: 20261124134448_outbox_role_copy_expiries.up.sql sha256:a0dffca70d4cb102bbe43bcdf6643a2cb542a50b55f396c004a8cdc859965250
-- Before rolling back past `20261124134448_outbox_role_copy_expiries`, run this query and roll back
-- only when it answers `0`, or let the outbox drain both tables first:
--
--     select
--       (select count(*) from outbox_role_copy_expiries where settled_at is null)
--       + (select count(*) from outbox_role_undelivered_notes where posted_at is null);
--
-- The release before this one has no expiry pass: an unsettled row is an event neither kept again
-- nor recorded undelivered, and an unposted note is a message nobody posts.
create table outbox_role_copy_expiries (
    event_id bigint not null,
    role text not null,
    keep_attempt integer not null check (keep_attempt >= 1),
    copy_sequence bigint not null,
    dedupe_key text not null,
    kept_at timestamptz not null,
    dropped_at timestamptz not null,
    received_at timestamptz not null default now(),
    next_attempt_at timestamptz,
    attempt_count integer not null default 0,
    settled_at timestamptz,
    outcome text check (outcome in ('kept', 'forwarded', 'skipped', 'carried', 'undelivered')),
    primary key (event_id, role, keep_attempt),
    check ((settled_at is null) = (outcome is null))
);

create index outbox_role_copy_expiries_unsettled on outbox_role_copy_expiries (received_at) where settled_at is null;

create table outbox_kept_expiry_cursor (
    id boolean primary key default true check (id),
    sequence bigint not null,
    stream_id text not null
);

create table outbox_role_undelivered_notes (
    event_id bigint not null,
    role text not null,
    issue_key text not null,
    artifact_id uuid,
    event_type text not null,
    keeps integer not null check (keeps >= 1),
    reason text not null check (reason in ('expired', 'copy_gone')),
    item_ref text,
    window_opened_at timestamptz not null,
    noted_at timestamptz not null default now(),
    posted_at timestamptz,
    message_id uuid,
    next_attempt_at timestamptz,
    attempt_count integer not null default 0,
    primary key (event_id, role),
    check ((posted_at is null) = (message_id is null))
);

create index outbox_role_undelivered_notes_unposted on outbox_role_undelivered_notes (window_opened_at) where posted_at is null;

create index outbox_role_undelivered_notes_window on outbox_role_undelivered_notes (issue_key, role, window_opened_at);
