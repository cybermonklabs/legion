-- 20270101122715_agent_sessions_held_turn.up.sql
--
-- The messages that a Claude Code session's bridge holds while its agent is busy in a turn, as the
-- bridge reports them (held_messages of PATCH /api/v2/agents/{session_id} with the reason
-- turn_running): held_turn_count, how many, null while it holds none. The session's plugin reports
-- record_unsaved into held_count and held_reason, so neither writer clears or replaces the other's
-- count. The live agent view shows them, and nothing that decides a delivery reads them.
--
-- Additive: the release before names its columns of agent_sessions and never reads this one, and a
-- nullable column with no default is a catalog change that rewrites no row. The check is not valid,
-- so it reads no stored row; each of them holds null, which it takes, and it refuses each later
-- write of a count of 0 or less. An image rollback leaves the column in place.
--
-- Locks: ACCESS EXCLUSIVE on agent_sessions for the catalog write. Each record of a session's use
-- waits behind it, so its wait for the lock ends after half a second, and the runner tries again.
set local lock_timeout = '500ms';

alter table public.agent_sessions
    add column held_turn_count bigint,
    add constraint agent_sessions_held_turn_check check (held_turn_count > 0) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (held_turn_count) on public.agent_sessions to dispatch_reader;
  end if;
end
$$;
