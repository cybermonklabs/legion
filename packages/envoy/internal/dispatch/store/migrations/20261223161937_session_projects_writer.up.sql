-- The trigger follows every event writer, including a previous build during rollout or rollback.
-- Its installation fences the old log with a short SHARE ROW EXCLUSIVE lock on events. The
-- range scan belongs to the release pass, so it does not run under this migration's writer lock.
-- Clear the old projection before the trigger can write a live pair; completion remains unset
-- until the pass commits all missing pairs. Rolling back the binary needs no schema rollback.
create table public.session_projects_backfill (
    singleton boolean primary key default true check (singleton),
    through_event bigint not null
);

delete from public.session_projects_filled;
delete from public.session_projects;

-- As with the event writer's owner path, the projection is not a request-role read or write.
create function public.events_session_projects_inserted() returns trigger
language plpgsql security definer set search_path = pg_catalog as $$
begin
    if tg_relid <> 'public.events'::regclass then
        raise exception 'session projects can only be recorded by the events trigger';
    end if;
    -- No uniqueness lock: an event transaction already holds its owner locks and can append
    -- under more than one owner. The readers use existence, not a count of concurrent inserts.
    insert into public.session_projects (session_id, project_key, first_at)
    select distinct named.session_id, owner.project_key, new.created_at
    from (select coalesce(
        (select i.project_key from public.issues i where i.key = new.issue_key),
        (select a.project_key from public.artifacts a where a.id = new.artifact_id),
        new.project_key) as project_key) owner
    cross join (values
        (case when new.actor->>'kind' = 'session' and new.actor->'proven' = 'true'::jsonb then new.actor->>'id' end),
        (case when new.actor->'act'->'session_proven' = 'true'::jsonb then new.actor->'act'->>'session' end)
    ) as named (session_id)
    where named.session_id ~ '\S' and owner.project_key <> ''
        and not exists (
            select 1 from public.session_projects held
            where held.session_id = named.session_id and held.project_key = owner.project_key);
    if found then
        perform pg_notify('dispatch_session_access_changed', '');
    end if;
    return null;
end $$;
revoke execute on function public.events_session_projects_inserted() from public;

create trigger events_session_projects_inserted
    after insert on public.events for each row
    when ((new.issue_key is not null or new.artifact_id is not null or new.project_key is not null)
        and ((new.actor->>'kind' = 'session' and new.actor->'proven' = 'true'::jsonb)
            or new.actor->'act'->'session_proven' = 'true'::jsonb))
    execute function public.events_session_projects_inserted();

-- Event IDs are allocated only after taking the table's write lock. The trigger takes over all
-- inserts after this point; an unproved act written before boot completes cannot enter the fill.
insert into public.session_projects_backfill (through_event)
select coalesce(max(id), 0) from public.events;
