set local lock_timeout = '500ms';
create or replace function public.agent_sessions_access_changed() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op <> 'UPDATE' or new.project_key is distinct from old.project_key or new.person is distinct from old.person
        or new.target_project_keys is distinct from old.target_project_keys or new.placed_by_broker is distinct from old.placed_by_broker
        or new.first_at is distinct from old.first_at or new.seen_before is distinct from old.seen_before then
        perform pg_notify('dispatch_session_access_changed', '');
    end if;
    return null;
end
$$;
