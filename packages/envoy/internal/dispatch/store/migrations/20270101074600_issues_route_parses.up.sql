-- 20270101074600_issues_route_parses.up.sql: an issue holds no route that model.ParseRoute refuses.
--
-- A write records who its event reaches (event_recipients), and reads the issue's route in SQL. A
-- route that does not parse matches neither of its patterns, so the write would record no recipient
-- for it, and the event would reach nobody by its route, without an error. The API refuses such a
-- route, but a write in SQL could store one.
--
-- issues_route_parses runs before each insert of an issue and each update that names its route,
-- and raises check_violation on a route that is neither role:<name> nor session:<id>. The two
-- patterns are model.RoleRoutePattern and model.SessionRoutePattern. It keeps null and the empty
-- text, which every reader takes as no route. The trigger is ENABLE ALWAYS, so it judges a write
-- under session_replication_role = replica too. A data-only restore with --disable-triggers leaves
-- it firing in ordinary sessions only, until
-- `alter table public.issues enable always trigger issues_route_parses` runs again.
--
-- create trigger and enable always trigger take SHARE ROW EXCLUSIVE on issues to the commit: a read
-- waits for nothing, and a write of an issue waits. A lock_timeout of 500 ms makes the migration
-- give up before it holds writers back behind an open write, and the runner applies it again. The
-- last statement reads every issue once under that lock, and fails where one holds a route that
-- the rule refuses, so no database records this version while it holds such a route.
--
-- The release before this one refuses the same routes in its API, so the guard refuses none of its
-- writes while both serve, and an image rollback leaves it in place.
set local lock_timeout = '500ms';

create function public.issues_route_parses() returns trigger
  language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  raise exception 'the route % of issue % is neither role:<name> nor session:<id>', to_jsonb(new.route), new.key
    using errcode = 'check_violation', constraint = 'issues_route_parses';
end
$$;

revoke execute on function public.issues_route_parses() from public;

create trigger issues_route_parses before insert or update of route on public.issues
  for each row when (new.route <> '' and new.route !~ '^role:([a-z0-9-]+)$' and new.route !~ '^session:([A-Za-z0-9_-]+)$')
  execute function public.issues_route_parses();
alter table public.issues enable always trigger issues_route_parses;

do $$
declare
  refused bigint;
  named text;
begin
  select count(*), (array_agg(format('%s with %s', key, to_jsonb(route)) order by key))[1] into refused, named
    from public.issues
   where route <> '' and route !~ '^role:([a-z0-9-]+)$' and route !~ '^session:([A-Za-z0-9_-]+)$';
  if refused > 0 then
    raise exception '% stored issue(s) hold a route that is neither role:<name> nor session:<id>, the first %: set or clear each such route on the release now serving, then deploy again', refused, named
      using errcode = 'check_violation', constraint = 'issues_route_parses';
  end if;
end
$$;
