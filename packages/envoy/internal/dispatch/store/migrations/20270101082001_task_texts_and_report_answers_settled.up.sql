-- Wait until each transaction has ended that was open when this migration began. 20270101082002 puts
-- a view over the copied rows in the place of each old table, and a transaction whose snapshot is
-- older than the copy would read no row through that view, without an error.
--
-- This is a migration of its own because 20270101082002 opens with its locks: this one holds no lock,
-- so the requests go on while it waits. After 30 seconds it refuses with the error of a lock that is
-- not available, and the runner tries it again.
--
-- pg_locks shows the transactions of every login. pg_stat_activity hides the start of the
-- transaction of another login from a login without extra rights.
--
-- With no row in the old tables it returns before the analyze. On an empty database an analyze
-- records that workflow_run_launches has no rows, and then each of its indexes costs the same.
set local lock_timeout = '3s';
do $$
declare
    open_then text[] := array(
        select l.virtualtransaction
        from pg_catalog.pg_locks l join pg_catalog.pg_stat_activity a on a.pid = l.pid
        where l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted
          and l.pid <> pg_catalog.pg_backend_pid()
          and a.datname = pg_catalog.current_database() and a.usesysid is not null);
begin
    if not exists (select from public.workflow_launch_task_texts)
       and not exists (select from public.workflow_run_report_acceptances)
       and not exists (select from public.workflow_run_report_refusals) then
        return;
    end if;
    for attempt in 1..600 loop
        if not exists (
            select from pg_catalog.pg_locks l
            where l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted
              and l.virtualtransaction = any (open_then)) then
            analyze public.workflow_run_launches, public.workflow_run_report_answers;
            return;
        end if;
        perform pg_catalog.pg_sleep(0.05);
    end loop;
    raise exception 'a transaction that began before the copy of the task texts and the report answers is still open'
        using errcode = 'lock_not_available', hint = 'Let it end, then run the migrations again.';
end
$$;
