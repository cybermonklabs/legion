-- A row that a trigger writes in a replica session gets its keys there too. Four tables have triggers of their sources that
-- are ENABLE ALWAYS, so the stamps of these tables are as well. A database that gets the sources alone, such as a logical
-- replication subscriber, then keeps these tables with their keys by itself.
--
-- workflow_sync_step(text) belongs to the triggers of the steps. So each role but its owner loses a right to call it.
--
-- Locks: SHARE ROW EXCLUSIVE on the four tables, which stops their writes and no read until the commit. Every lock is
-- taken at once, and after lock_timeout the runner tries again.
set local lock_timeout = '500ms';

do $rights$
declare
  held record;
begin
  for held in select distinct granted.grantee::regrole::text as role
      from pg_catalog.pg_proc p cross join lateral pg_catalog.aclexplode(p.proacl) granted
     where p.oid = 'public.workflow_sync_step(text)'::regprocedure and granted.grantee not in (0, p.proowner) loop
    execute 'revoke all on function public.workflow_sync_step(text) from ' || held.role || ' cascade';
  end loop;
end
$rights$;

lock table public.comment_list_marks, public.comment_watermarks, public.issues_never_appended, public.workflow_step_order
  in share row exclusive mode nowait;
alter table public.comment_list_marks enable always trigger zz_row_security_stamp;
alter table public.comment_list_marks enable always trigger zz_row_security_stamp_unfilled;
alter table public.comment_watermarks enable always trigger zz_row_security_stamp;
alter table public.comment_watermarks enable always trigger zz_row_security_stamp_unfilled;
alter table public.issues_never_appended enable always trigger zz_row_security_stamp;
alter table public.issues_never_appended enable always trigger zz_row_security_stamp_unfilled;
alter table public.workflow_step_order enable always trigger zz_row_security_stamp;
alter table public.workflow_step_order enable always trigger zz_row_security_stamp_unfilled;
