-- The record of subscriber removals by a credential that names a session but proves none, which
-- the native removal step's turn-on reads before it writes native_removal_latch: the time of the
-- last such removal of each kind of credential, the time a release that keeps this record first
-- served, and the minute heartbeat whose gaps start a new span.
--
-- unproven_session_removals holds one row for each kind: transition (the deployment's shared agent
-- token, whose actor's origin names no tmux pane), tmux (an actor whose origin names a tmux pane)
-- and other (every other such credential). A removal raises its kind's last_at with greatest(), so
-- no write lowers it.
--
-- unproven_session_removals_since holds one row at most under a constant key. A server inserts it
-- once it serves, with on conflict do nothing, so started_at is the first serving of a release
-- that keeps the record and no later start moves it. Each server's minute tick sets heartbeat_at,
-- and sets span_started_at where the heartbeat before it is more than 10 minutes old, so
-- span_started_at is the start of the latest span with no gap of more than 10 minutes. The tick
-- is the only write that moves span_started_at.
--
-- The release before this one reads and writes neither table, so it rolls beside this one, and a
-- rollback of the image needs no down migration.
--
-- Locks: every lock it takes is on the tables it creates, which no transaction of the release
-- before reads or writes, so it waits for no other session.
create table unproven_session_removals (
    kind text primary key check (kind in ('transition', 'tmux', 'other')),
    last_at timestamptz not null
);

create table unproven_session_removals_since (
    id boolean primary key default true check (id),
    started_at timestamptz not null,
    span_started_at timestamptz not null,
    heartbeat_at timestamptz not null
);
