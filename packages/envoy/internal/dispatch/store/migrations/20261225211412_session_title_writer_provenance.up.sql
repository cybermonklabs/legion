-- A title belongs to the credential recorded on the event that stamped it, which a session's later owner does not change.
-- The release before this one writes a title without its actor, so the exact event supplies it before the key stamp runs.
-- Stored titles are repaired in committed key-fill batches; this migration reads no row.
set local lock_timeout = '500ms';
create function public.session_titles_writer_source() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'UPDATE' and new.writer_actor is not distinct from old.writer_actor
        and (new.session_id is distinct from old.session_id or new.title is distinct from old.title or new.titled_at is distinct from old.titled_at) then
        new.writer_actor := null;
    end if;
    if new.writer_actor is null then
        select event.actor into new.writer_actor
        from public.events event
        where event.actor ->> 'kind' = 'session' and event.actor ->> 'id' = new.session_id
            and event.created_at = new.titled_at
            and event.actor -> 'origin' ->> 'session_title' = new.title
        order by event.id
        limit 1;
    end if;
    return new;
end
$$;
revoke all on function public.session_titles_writer_source() from public;
create trigger session_titles_writer_source before insert or update on public.session_titles
    for each row execute function public.session_titles_writer_source();
