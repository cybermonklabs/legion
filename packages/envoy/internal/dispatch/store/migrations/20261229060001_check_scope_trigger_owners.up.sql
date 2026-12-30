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
-- A trigger that stands on another owner's table keeps firing without EXECUTE, so the migration refuses to run beside
-- one. A trigger that is not committed yet is in no catalog that this migration can read, so it first looks for each
-- open or prepared transaction that can have made one. CREATE TRIGGER takes SHARE ROW EXCLUSIVE on its table before
-- PostgreSQL asks for EXECUTE, and its transaction holds that lock to its end; a reader holds no such lock. The code of
-- that refusal has the runner try again for some minutes.
--
-- The two looks stay two statements in this order: a transaction gives up its locks only once its work can be seen, so
-- the second look sees every trigger of a transaction that the first one no longer found. That holds under READ
-- COMMITTED alone, which the runner's connections have, so the migration refuses any other level.
--
-- Only the rights of functions change. That locks no table, and an image rollback needs nothing.

do $bindings$
declare
  unfinished text;
  foreign_triggers text;
begin
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('this migration needs read committed: under %s it would miss a trigger that is committed while it runs',
        current_setting('transaction_isolation'));
  end if;

  select string_agg(format('%s holds a lock on table %s',
           case when session.pid is not null then format('process %s of %s', session.pid, quote_ident(session.usename))
             when prepared.gid is not null then format('the prepared transaction %L of %s', prepared.gid, quote_ident(prepared.owner))
             else 'an unknown transaction' end,
           held.relation::regclass), '; ' order by held.pid, held.virtualtransaction, held.relation)
    into unfinished
    from pg_catalog.pg_locks held
    left join pg_catalog.pg_stat_activity session on session.pid = held.pid
    left join lateral (
      select p.gid, p.owner from pg_catalog.pg_prepared_xacts p
        join pg_catalog.pg_locks own on own.locktype = 'transactionid' and own.transactionid = p.transaction
       where held.pid is null and own.virtualtransaction = held.virtualtransaction) prepared on true
   where held.locktype = 'relation' and held.mode = 'ShareRowExclusiveLock' and held.granted
     and held.database = (select oid from pg_catalog.pg_database where datname = current_database())
     and held.pid is distinct from pg_backend_pid();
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
