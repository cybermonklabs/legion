-- 20270102091500_session_notice_group.up.sql: the notice of a changed session says which group of sessions it is of.
--
-- A server that hears it forgets the remembered sessions of that group alone (events.SessionGroup), where an empty message
-- makes it forget all of them. A server of an earlier release reads no message and forgets all, as before.
--
-- Locks: none on a table. Rollback: 20270102091500_session_notice_group.down.sql.
set local lock_timeout = '500ms';
create or replace function public.agent_sessions_access_changed() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op <> 'UPDATE' or new.project_key is distinct from old.project_key or new.person is distinct from old.person
        or new.target_project_keys is distinct from old.target_project_keys or new.placed_by_broker is distinct from old.placed_by_broker
        or new.first_at is distinct from old.first_at or new.seen_before is distinct from old.seen_before then
        perform pg_notify('dispatch_session_access_changed', left(encode(sha256(convert_to(new.id, 'UTF8')), 'hex'), 4));
    end if;
    return null;
end
$$;
