-- 20261215143138_answer_names_notify.up.sql — each write that moves what a caller sees of one
-- session or one person announces that name.
--
-- The answer hold (internal/dispatch/api/answer_hold.go) holds every JSON answer to what its
-- caller sees of the sessions, persons and projects it names. To answer without reading those
-- names again on every answer, each process keeps what it has decided of each name
-- (api.AnswerNames) and drops one decision when a write moves it. These triggers are what tells
-- it: each notifies dispatch_answer_names at its transaction's commit, with the payload
-- `s:<session id>`, `p:<login>`, or empty, which drops everything.
--
-- The tables are those the two rules read. access.SessionClause reads session_projects,
-- route_roster_session_projects, which route_roster's own trigger keeps, and
-- session_projects_filled; the hold's own test of the sessions the store knows reads
-- session_owners and session_reached_projects beside session_projects and the roster's records;
-- access.PersonClause reads people, projects, project_access and access_group_members. A write of
-- the last three announces dispatch_access_changed already (store.AnnounceAccessChange), which the
-- hold takes as a drop of everything, so they need no trigger here; this migration covers the
-- rest.
--
-- Statement-level triggers with transition tables, so one statement that writes many rows sends
-- one round of notifications rather than one for each row. A statement that moves more than 100
-- distinct names sends the empty payload instead, which drops everything: a backfill that writes
-- every pair is one notification, not a hundred thousand. pg_notify queues its payload in the
-- transaction, and Postgres delivers it only if that transaction commits, so a rolled-back write
-- announces nothing. No trigger reads a row outside its own transition table and none can refuse
-- the write it follows: each is a select over the rows the statement wrote.
--
-- route_roster is rewritten every few seconds with the listener's answer, almost always the same
-- sessions and the same projects, so its trigger compares the old and the new records and
-- announces only the session ids whose presence or whose projects changed. A rewrite that changes
-- nothing announces nothing.
--
-- This migration adds triggers and the functions they run. It reads no row of any table outside a
-- trigger's own transition tables, rewrites none and refuses none, and the release before this one
-- neither listens on the channel nor is affected by the notifications, so it rolls beside this
-- one. The census answers 0, and rolling back past it is an image rollback alone.

create function announce_answer_names(kind text, names text[]) returns void
language plpgsql as $$
declare
    distinct_names text[];
begin
    select array(select distinct name from unnest(names) as name where name is not null and name <> '')
      into distinct_names;
    if cardinality(distinct_names) = 0 then
        return;
    end if;
    -- More names than one notification should carry: drop everything instead.
    if cardinality(distinct_names) > 100 then
        perform pg_notify('dispatch_answer_names', '');
        return;
    end if;
    perform pg_notify('dispatch_answer_names', kind || ':' || name) from unnest(distinct_names) as name;
end
$$;

create function announce_session_projects() returns trigger language plpgsql as $$
begin
    if tg_op = 'INSERT' then
        perform announce_answer_names('s', array(select session_id from inserted));
    else
        perform announce_answer_names('s', array(select session_id from deleted));
    end if;
    return null;
end
$$;

create trigger session_projects_answer_names_insert
    after insert on session_projects
    referencing new table as inserted
    for each statement execute function announce_session_projects();

create trigger session_projects_answer_names_delete
    after delete on session_projects
    referencing old table as deleted
    for each statement execute function announce_session_projects();

create trigger session_owners_answer_names_insert
    after insert on session_owners
    referencing new table as inserted
    for each statement execute function announce_session_projects();

create trigger session_owners_answer_names_delete
    after delete on session_owners
    referencing old table as deleted
    for each statement execute function announce_session_projects();

-- A pair of session_reached_projects makes its session one the store knows, so its insert moves
-- what the hold decides of that session. Nothing removes a pair (migration
-- 20261121150000_session_reached_projects), so no delete has a trigger.
create trigger session_reached_projects_answer_names_insert
    after insert on session_reached_projects
    referencing new table as inserted
    for each statement execute function announce_session_projects();

-- The roster's records as a map from session id to its projects, for the comparison below: a
-- record with no projects key is held as JSON null, which is distinct from every list, so a
-- listener that stops naming a session's projects announces that session.
create function roster_session_projects(sessions jsonb) returns jsonb
language sql immutable
begin atomic
    select coalesce((
        select jsonb_object_agg(listed->>'session_id', coalesce(listed->'projects', 'null'::jsonb))
        from jsonb_array_elements(sessions) listed
        where listed->>'session_id' is not null
    ), '{}'::jsonb);
end;

create function announce_route_roster() returns trigger language plpgsql as $$
declare
    was jsonb := '{}'::jsonb;
    now_held jsonb := '{}'::jsonb;
begin
    if tg_op <> 'INSERT' then
        select coalesce(jsonb_object_agg(key, value), '{}'::jsonb) into was
        from deleted, lateral jsonb_each(roster_session_projects(deleted.sessions));
    end if;
    if tg_op <> 'DELETE' then
        select coalesce(jsonb_object_agg(key, value), '{}'::jsonb) into now_held
        from inserted, lateral jsonb_each(roster_session_projects(inserted.sessions));
    end if;
    perform announce_answer_names('s', array(
        select key from jsonb_each(was || now_held)
        where was->key is distinct from now_held->key
    ));
    return null;
end
$$;

create trigger route_roster_answer_names_insert
    after insert on route_roster
    referencing new table as inserted
    for each statement execute function announce_route_roster();

-- Every update, not only one of sessions: Postgres refuses transition tables on a trigger that
-- names columns, and the comparison already announces nothing for a rewrite that moves nothing.
create trigger route_roster_answer_names_update
    after update on route_roster
    referencing old table as deleted new table as inserted
    for each statement execute function announce_route_roster();

create trigger route_roster_answer_names_delete
    after delete on route_roster
    referencing old table as deleted
    for each statement execute function announce_route_roster();

-- session_projects_filled stands between two readings of every session (the clause's `filled`
-- argument), so its write moves every decision at once.
create function announce_everything_answer_names() returns trigger language plpgsql as $$
begin
    perform pg_notify('dispatch_answer_names', '');
    return null;
end
$$;

create trigger session_projects_filled_answer_names_insert
    after insert on session_projects_filled
    for each statement execute function announce_everything_answer_names();

create trigger session_projects_filled_answer_names_delete
    after delete on session_projects_filled
    for each statement execute function announce_everything_answer_names();

-- A person is hidden only where a people row holds the login, and the row's member_kind decides
-- whether a public project reaches it (access.PersonClause, store.PersonSeesProjectSQL), so a
-- write of either moves a decision. The sign-in columns do not, so an update announces only the
-- logins whose member_kind it changed, and an ordinary sign-in announces nothing. The update
-- trigger takes every update, since Postgres refuses transition tables on one that names columns.
create function announce_people_answer_names() returns trigger language plpgsql as $$
begin
    if tg_op = 'INSERT' then
        perform announce_answer_names('p', array(select email from inserted));
    elsif tg_op = 'DELETE' then
        perform announce_answer_names('p', array(select email from deleted));
    else
        perform announce_answer_names('p', array(
            select inserted.email from inserted
            join deleted on deleted.email = inserted.email
            where deleted.member_kind is distinct from inserted.member_kind
        ));
    end if;
    return null;
end
$$;

create trigger people_answer_names_insert
    after insert on people
    referencing new table as inserted
    for each statement execute function announce_people_answer_names();

create trigger people_answer_names_delete
    after delete on people
    referencing old table as deleted
    for each statement execute function announce_people_answer_names();

create trigger people_answer_names_update
    after update on people
    referencing old table as deleted new table as inserted
    for each statement execute function announce_people_answer_names();
