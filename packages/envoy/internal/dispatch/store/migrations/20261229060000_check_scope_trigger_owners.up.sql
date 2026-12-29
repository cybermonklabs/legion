-- 20261229060000_check_scope_trigger_owners.up.sql — a write marks the checks of every issue that it concerns, whoever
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
-- PostgreSQL asks for EXECUTE on a trigger's function when the trigger is made, not when it fires. A role that may
-- execute one of these functions can bind it to a table of its own, whose column types bring that role's casts, and
-- those then run as the owner. PUBLIC loses EXECUTE on every trigger function of public, also on one that runs with the
-- rights of the writer, because a trigger bound to that one stays when a later migration turns it over to its owner.
--
-- A trigger that stands on another owner's table keeps firing without EXECUTE, so the migration refuses to run beside
-- one. It cannot see a trigger that an open transaction has made.
--
-- A comment marks each function that PUBLIC could execute and keeps the comment that stood there, because the down file
-- must give back that and no more.
--
-- Only the rights and the comments of functions change. That locks no table, and an image rollback needs nothing.
do $bindings$
declare
  open_function record;
  foreign_triggers text;
begin
  for open_function in
    select p.oid::regprocedure as name, pg_catalog.obj_description(p.oid, 'pg_proc') as comment
      from pg_catalog.pg_proc p
     where p.pronamespace = 'public'::regnamespace and p.prorettype = 'pg_catalog.trigger'::regtype
       and pg_catalog.pg_get_userbyid(p.proowner) = current_user
       and exists (select from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) held
         where held.grantee = 0 and held.privilege_type = 'EXECUTE')
     order by p.proname
  loop
    execute format('revoke execute on function %s from public', open_function.name);
    execute format('comment on function %s is %L', open_function.name,
      jsonb_build_object('public_execute_before_20261229060000', jsonb_build_object('comment', open_function.comment)));
  end loop;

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
revoke all on function public.check_scope_owe_applicability() from public;

alter function public.check_scope_owe_document_version() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_document_version() from public;

alter function public.check_scope_owe_former_head() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_former_head() from public;

alter function public.check_scope_owe_head() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_head() from public;

alter function public.check_scope_owe_link() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_link() from public;

alter function public.check_scope_owe_window_repository() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_window_repository() from public;

alter function public.check_states_owe_issue_tree() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_issue_tree() from public;

alter function public.check_states_owe_merge_basis() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_merge_basis() from public;

alter function public.check_states_owe_project() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_project() from public;

alter function public.check_states_owe_project_approval_requirement() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_project_approval_requirement() from public;

alter function public.check_states_owe_reparented_approval() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_reparented_approval() from public;

alter function public.check_states_owe_verification_approval() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_verification_approval() from public;
