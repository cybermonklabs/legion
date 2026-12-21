-- A box session reserves the move of its own id onto one Sandbox (POST /api/v2/session-moves),
-- proven by its own box sign-in token. The session watch consumes the reservation once, by the
-- Sandbox's uid, and records that id on the Sandbox (POST /api/v2/session-moves/consume). Nothing
-- of the session moves: the pod runs under the same id.
create table session_moves (
    session_id text primary key,
    person text not null,
    source_machine text not null,
    sandbox_uid uuid not null unique,
    expires_at timestamptz not null,
    consumed_at timestamptz,
    created_at timestamptz not null default clock_timestamp()
);
