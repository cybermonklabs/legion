-- 20270102120929_session_access_notice_names_its_session.up.sql: a changed row of agent_sessions tells each process which session it is of.
--
-- The message is the SHA-256 hash in hex of an id that is a UUID, and empty for any other, as events.SessionAccessName writes it:
-- every login that can connect to the database may hear the channel, and could guess an id that somebody chose. A process then
-- forgets what it remembers of that session alone, or of every session where the message is empty.
--
-- A server of the release before forgets every session at any message, so both releases run on this function.
create or replace function public.agent_sessions_access_changed() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op <> 'UPDATE' or new.project_key is distinct from old.project_key or new.person is distinct from old.person
        or new.target_project_keys is distinct from old.target_project_keys or new.placed_by_broker is distinct from old.placed_by_broker
        or new.first_at is distinct from old.first_at or new.seen_before is distinct from old.seen_before then
        perform pg_notify('dispatch_session_access_changed',
            case when new.id ~ '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' then encode(sha256(convert_to(new.id, 'UTF8')), 'hex') else '' end);
    end if;
    return null;
end
$$;
