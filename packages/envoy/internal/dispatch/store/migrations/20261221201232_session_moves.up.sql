-- A box session reserves the move of its own id onto one Sandbox (POST /api/v2/session-moves),
-- proven by its own box sign-in token. The session watch consumes the reservation once, by the
-- Sandbox's uid, and records that id on the Sandbox (POST /api/v2/session-moves/consume). Nothing
-- of the session moves: the pod runs under the same id.
--
-- A row is keyed by its Sandbox uid and never deleted once consumed, so a uid serves one move,
-- once, whatever reservation follows. A session holds at most one reservation not yet consumed;
-- one that expired unconsumed is removed by the session's next reservation.
create table session_moves (
    sandbox_uid uuid primary key,
    session_id text not null,
    person text not null,
    source_machine text not null,
    expires_at timestamptz not null,
    consumed_at timestamptz,
    created_at timestamptz not null default clock_timestamp()
);

create unique index session_moves_one_pending on session_moves (session_id) where consumed_at is null;

-- Dispatch asks whether a session moved (a consumed row of its id) on each pod token's request.
create index session_moves_moved on session_moves (session_id) where consumed_at is not null;
