-- 20261229060001_check_scope_trigger_owners.up.sql: a write marks the checks of every issue that it concerns, whoever
-- makes it.
--
-- These trigger functions look for the issues whose checks a write can change. With the rights of the writer they miss
-- each issue that a row policy hides from the writer. Its checks are then not settled again, and no error says so. So
-- they run as their owner. They answer nothing to the writer. What they call runs with their rights then, so the
-- functions below them keep the rights of their callers.
--
-- search_path names public before pg_temp, so each table in their texts is the one in public.
--
-- create or replace function takes both back, unless the new text says them again
-- (TestAReplacedFunctionKeepsRunningAsItsOwner).
--
-- A trigger on another role's table that runs one of these functions would run that role's code with the owner's
-- rights, and it keeps firing without EXECUTE. trigger_functions_closed took EXECUTE from PUBLIC, and PostgreSQL asks
-- for it when a trigger is made. So the migration takes three looks, each in a statement of its own, and refuses
-- beside what it finds:
--
-- 1. A role that may execute a trigger function by name, or PUBLIC where one of the twelve functions below is still
--    open to it, as after a run that left trigger_functions_closed out. This look comes first, because such a role
--    could make a trigger after the other looks, and that trigger would stay when the right is taken away. A function
--    that only another migration would turn over to its owner stops nothing here.
-- 2. An open or prepared transaction that can have made a trigger, which is in no catalog that this migration can
--    read. CREATE TRIGGER takes SHARE ROW EXCLUSIVE on its table before PostgreSQL asks for EXECUTE, and its
--    transaction holds that lock to its end. A reader and an ordinary write hold no such lock. A lock on a table of
--    this migration's own role does not count, because look 3 lets a trigger on such a table pass too, and a server's
--    worker takes one at each pass (legionfacts, lockCursors). A table that the open transaction has just made has no
--    owner to read yet, so it counts. The code of this refusal has the runner try again for some minutes.
-- 3. A trigger on another role's table. A transaction gives up its locks only once its work can be seen, so this look
--    sees every trigger of a transaction that look 2 no longer found. That holds under READ COMMITTED alone, which
--    the runner's connections have, so the migration refuses any other level.
--
-- Only the rights of functions change. That locks no table, and an image rollback needs nothing.

do $bindings$
declare
  open_rights text;
  unfinished text;
  foreign_triggers text;
begin
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('this migration needs read committed: under %s it would miss a trigger that is committed while it runs',
        current_setting('transaction_isolation'));
  end if;

  select string_agg(format('%s may execute public.%I()',
           case held.grantee when 0 then 'PUBLIC' else held.grantee::regrole::text end, p.proname),
           '; ' order by p.proname, held.grantee)
    into open_rights
    from pg_catalog.pg_proc p
    cross join lateral pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) held
   where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype
     and held.privilege_type = 'EXECUTE' and held.grantee <> p.proowner
     and (held.grantee <> 0 or p.proname in (
       'check_scope_owe_applicability', 'check_scope_owe_document_version', 'check_scope_owe_former_head',
       'check_scope_owe_head', 'check_scope_owe_link', 'check_scope_owe_window_repository',
       'check_states_owe_issue_tree', 'check_states_owe_merge_basis', 'check_states_owe_project',
       'check_states_owe_project_approval_requirement', 'check_states_owe_reparented_approval',
       'check_states_owe_verification_approval'));
  if open_rights is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a role that may execute a trigger function can make a trigger that runs the role''s own code as %I: %s; revoke each such right, then migrate again',
        current_user, open_rights);
  end if;

  select string_agg(format('%s holds a lock on table %s',
           case when session.pid is not null then format('process %s of %s', session.pid, quote_ident(session.usename))
             when prepared.gid is not null then format('the prepared transaction %L of %s', prepared.gid, quote_ident(prepared.owner))
             else 'an unknown transaction' end,
           held.relation::regclass), '; ' order by held.pid, held.virtualtransaction, held.relation)
    into unfinished
    from pg_catalog.pg_locks held
    left join pg_catalog.pg_class locked on locked.oid = held.relation
    left join pg_catalog.pg_stat_activity session on session.pid = held.pid
    left join lateral (
      select p.gid, p.owner from pg_catalog.pg_prepared_xacts p
        join pg_catalog.pg_locks own on own.locktype = 'transactionid' and own.transactionid = p.transaction
       where held.pid is null and own.virtualtransaction = held.virtualtransaction) prepared on true
   where held.locktype = 'relation' and held.mode = 'ShareRowExclusiveLock' and held.granted
     and held.database = (select oid from pg_catalog.pg_database where datname = current_database())
     and held.pid is distinct from pg_backend_pid()
     and pg_catalog.pg_get_userbyid(locked.relowner) is distinct from current_user;
  if unfinished is not null then
    raise exception using errcode = 'lock_not_available',
      message = format('an open transaction can have made a trigger that would run its owner''s code as %I: %s; if one does not end by itself, end its session or roll the prepared transaction back, then migrate again',
        current_user, unfinished);
  end if;

  select string_agg(format('%I on %I.%I, which %I owns, runs public.%I()',
           t.tgname, n.nspname, c.relname, pg_catalog.pg_get_userbyid(c.relowner), p.proname),
           '; ' order by n.nspname, c.relname, t.tgname)
    into foreign_triggers
    from pg_catalog.pg_trigger t
    join pg_catalog.pg_class c on c.oid = t.tgrelid
    join pg_catalog.pg_namespace n on n.oid = c.relnamespace
    join pg_catalog.pg_proc p on p.oid = t.tgfoid
   where p.pronamespace = 'public'::regnamespace and pg_catalog.pg_get_userbyid(c.relowner) <> current_user;
  if foreign_triggers is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a trigger on a table that %I does not own could run its owner''s code as %I: %s; remove each such trigger, then migrate again',
        current_user, current_user, foreign_triggers);
  end if;
end
$bindings$;

alter function public.check_scope_owe_applicability() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_scope_owe_document_version() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_scope_owe_former_head() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_scope_owe_head() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_scope_owe_link() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_scope_owe_window_repository() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_states_owe_issue_tree() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_states_owe_merge_basis() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_states_owe_project() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_states_owe_project_approval_requirement() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_states_owe_reparented_approval() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_states_owe_verification_approval() security definer set search_path = pg_catalog, public, pg_temp;
