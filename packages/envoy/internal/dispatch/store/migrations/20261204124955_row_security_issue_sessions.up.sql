-- 20261204124955_row_security_issue_sessions.up.sql — row security on issue_sessions
-- (20261204124950): the table takes the policy of the issue it names (class I), and the five
-- functions of 20261204124951 that keep it in step with events, recompute_issue_session and the
-- four functions of events' triggers, run as their owner.
--
-- Class I: a row of issue_sessions says that a session acted on an issue and when it first did,
-- content of that issue's project, so it passes where the issue it names passes the project rule
-- (dispatch_issue_visible), as each class I table's own migration (20261128165654 to
-- 20261128165703) does.
-- The table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the issue the row names passes dispatch_issue_visible. Only dispatch_app meets
-- the third arm. An event of an issue holds no project and no document (events_one_owner), so
-- events' policy judges each one by the same dispatch_issue_visible: a request reads the pairs of
-- the issues whose events it reads, and the Legion board's read of phase work
-- (legion.PhaseWorkOf) answers what it answered when it read events. The table's owner bypasses
-- row security, which is not forced, so the migrations, the system pool (the Legion facts
-- consumer, legionfacts.Run, and the boot's fill, store.FillIssueSessions) and the release before
-- this one, which run as the owner, read and write every row as before, and every other role (the
-- read login) passes the first arm. The policy names no role, so it is made before dispatch_app
-- exists. issue_sessions_fill (20261204124952), the fill's one progress row, which no request
-- reads, holds no content of a project and stays class N. store.RowSecurityClasses names each
-- table's class and reason, and store.TestEveryTableIsClassedForRowSecurity holds them to the
-- catalog.
--
-- The five functions: events' constraint triggers on insert, on an update of issue_key, actor or
-- created_at, and on delete run events_issue_sessions_inserted, _updated and _deleted, deferred to
-- the commit of the write that fires them, a request's write among them; the update and the
-- delete function call recompute_issue_session for each pair of the event row; the truncate
-- trigger runs events_issue_sessions_truncated. As their invoker, a request's commit ran each of
-- their statements on issue_sessions, and recompute_issue_session's read of events, under its
-- viewer's row security as the issue stood at the commit, not at the write: a request that wrote
-- a session's event on an issue of a public project, which events' policy admitted, failed at its
-- commit on issue_sessions' policy where the project turned private, hidden from the writer,
-- before the commit. So each is replaced as security definer, with search_path pinned to
-- pg_catalog, public, as the other owner-run functions of this release are
-- (20261128165628_row_security_functions): each writes only the pair of the event row the writer
-- was allowed to write, and reads events only by that row's own keys, its issue and its session,
-- so the pair's first_at is the earliest created_at of every event of the pair, as the owner's
-- group by over events gives. The truncate function deletes every pair on a truncate of events,
-- which dispatch_app is not granted, and reads no table. The signatures and the bodies, which
-- name each table and function by its schema, are 20261204124951's, and its triggers stay as they
-- are. Each returns nothing to its caller, so the caller learns nothing it cannot read. store's
-- TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each runs, and
-- store's TestARequestWriteOfASessionEventKeepsIssueSessionsWhenItsIssueTurnsHiddenBeforeItCommits
-- commits, as the request role, an insert, an update and a delete of a session's event whose
-- issue turns hidden from the writer before the commit.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on issue_sessions for the moment it runs, bounded by the runner's lock_timeout and
-- tried again as every lock wait is, and reads no row. CREATE OR REPLACE FUNCTION writes the
-- function's row of pg_proc alone. So the census admits the migration at any table size
-- (pgmigrate's catalog-only kinds). No row is read, rewritten or refused, and the census answers
-- 0. Rollback is an image rollback: the release before this one runs as the owner and meets no
-- policy, and its writes fire the triggers, for which the functions write the rows they wrote
-- before.
--
-- It names no role, so it comes before 20261209203104_dispatch_app_role.

alter table public.issue_sessions enable row level security;
create policy viewer on public.issue_sessions for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(issue_sessions.issue_key))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(issue_sessions.issue_key));

create or replace function public.recompute_issue_session(p_issue_key text, p_session_id text) returns void
language plpgsql security definer set search_path = pg_catalog, public as $$
declare
  earliest timestamptz;
begin
  -- Create or lock the pair's row atomically in one statement so concurrent inserts, updates and
  -- deletes of the pair serialize on this row with no gap between existence check and lock.
  insert into public.issue_sessions (issue_key, session_id, first_at)
  values (p_issue_key, p_session_id, 'infinity')
  on conflict (issue_key, session_id) do update
     set first_at = public.issue_sessions.first_at;

  select min(e.created_at)
    into earliest
    from public.events e
   where e.issue_key = p_issue_key
     and e.actor->>'kind' = 'session'
     and e.actor->>'id' = p_session_id;

  if earliest is null then
    delete from public.issue_sessions s
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  else
    update public.issue_sessions s
       set first_at = earliest
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  end if;
end;
$$;

create or replace function public.events_issue_sessions_inserted() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  insert into public.issue_sessions (issue_key, session_id, first_at)
  values (new.issue_key, new.actor->>'id', new.created_at)
  on conflict (issue_key, session_id) do update
     set first_at = excluded.first_at
   where excluded.first_at < public.issue_sessions.first_at;
  return null;
end;
$$;

create or replace function public.events_issue_sessions_updated() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
declare
  old_ok boolean := old.issue_key is not null and old.actor->>'kind' = 'session' and old.actor->>'id' is not null;
  new_ok boolean := new.issue_key is not null and new.actor->>'kind' = 'session' and new.actor->>'id' is not null;
  old_session text := old.actor->>'id';
  new_session text := new.actor->>'id';
begin
  if old_ok and new_ok then
    if (old.issue_key, old_session) = (new.issue_key, new_session) then
      perform public.recompute_issue_session(new.issue_key, new_session);
    elsif (old.issue_key, old_session) < (new.issue_key, new_session) then
      perform public.recompute_issue_session(old.issue_key, old_session);
      perform public.recompute_issue_session(new.issue_key, new_session);
    else
      perform public.recompute_issue_session(new.issue_key, new_session);
      perform public.recompute_issue_session(old.issue_key, old_session);
    end if;
  elsif old_ok then
    perform public.recompute_issue_session(old.issue_key, old_session);
  elsif new_ok then
    perform public.recompute_issue_session(new.issue_key, new_session);
  end if;
  return null;
end;
$$;

create or replace function public.events_issue_sessions_deleted() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  perform public.recompute_issue_session(old.issue_key, old.actor->>'id');
  return null;
end;
$$;

create or replace function public.events_issue_sessions_truncated() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  delete from public.issue_sessions;
  return null;
end;
$$;
