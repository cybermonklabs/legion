-- pgmigrate:non-transactional
-- 20261225172200_events_act_session.up.sql — find a session used by a stored person's act.
--
-- RecordSessionUse must distinguish a new session from one used before agent_sessions existed,
-- including a personal credential that named it only in actor.act.session. The top-level actor
-- index covers no such row. A partial expression index keeps that first-use lookup bounded by
-- the session rather than the whole event history, while older builds keep writing unchanged.
--
-- CONCURRENTLY lets events reads and writes continue during the build. The migration runner bounds
-- lock waits, drops an invalid index left by an interrupted build and tries it again. A rollback
-- leaves the index in place; an older build does not name it.
create index concurrently if not exists events_act_session
    on events ((actor -> 'act' ->> 'session'))
    where actor -> 'act' ->> 'session' is not null;
