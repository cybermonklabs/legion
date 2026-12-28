-- Order a command publication with changes to the sessions it names, even before
-- the first affiliation exists. A roster replacement can remove a session too.
create function command_session_change() returns trigger language plpgsql as $$
declare
    sessions text[];
begin
    if tg_table_name = 'route_roster_session_projects' then
        if tg_op <> 'INSERT' then
            sessions := array(select jsonb_object_keys(projects) from prior);
        end if;
        if tg_op <> 'DELETE' then
            sessions := sessions || array(select jsonb_object_keys(projects) from following_rows);
        end if;
    else
        if tg_op <> 'INSERT' then
            sessions := array(select session_id from prior);
        end if;
        if tg_op <> 'DELETE' then
            sessions := sessions || array(select session_id from following_rows);
        end if;
    end if;
    perform pg_advisory_xact_lock(hashtext('dispatch-command-session'), key)
    from (select distinct hashtext(id) as key from unnest(sessions) ids(id) order by 1 offset 0) ordered;
    return null;
end $$;

do $$
declare
    relation text;
begin
    foreach relation in array array['session_projects', 'session_owners', 'session_reached_projects', 'route_roster_session_projects'] loop
        execute format('create trigger command_session_insert after insert on %I
            referencing new table as following_rows for each statement execute function command_session_change()', relation);
        execute format('create trigger command_session_update after update on %I
            referencing old table as prior new table as following_rows for each statement execute function command_session_change()', relation);
        execute format('create trigger command_session_delete after delete on %I
            referencing old table as prior for each statement execute function command_session_change()', relation);
    end loop;
end $$;

-- The global private-project shortcut and the fill marker can change the
-- visibility of a session that neither write can enumerate.
create function command_privacy_change() returns trigger language plpgsql as $$
begin
    lock table session_projects_filled in row exclusive mode;
    if tg_op = 'DELETE' then
        return old;
    end if;
    return new;
end $$;

create trigger command_private_project_created after insert on projects
    for each row when (new.visibility = 'private') execute function command_privacy_change();
create trigger command_private_project_removed before delete on projects
    for each row when (old.visibility = 'private') execute function command_privacy_change();
create trigger command_privacy_changed before update of visibility on projects
    for each row when (old.visibility <> new.visibility) execute function command_privacy_change();
