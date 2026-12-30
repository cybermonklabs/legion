-- A transaction that was open when dispatch_role_for_build was replaced keeps the role that it began with. It would meet
-- the rights and policies of later files as dispatch_app, and they would refuse a save that it is about to make. So the
-- release waits here for each such transaction, for as long as a write may run (contracts.IdempotencyRunLimit). Then it
-- fails: the release before serves on, and the next try starts again with this file. The wait locks no table.
--
-- No connection says whether it serves a request. So each transaction of the server's login counts that began by the
-- time the function was replaced. A backup and the vacuum of the embeddings' index can run for longer, and never take a
-- request's role, so these two do not count.
--
-- The row of the file before this one says when that file's transaction began. It committed within five minutes, the
-- runner's bound on a statement. A transaction that began later than that asked the new function, also where this file
-- runs a second time.
--
-- The error names no query, whose text can hold private words.
set local statement_timeout = '11min';
do $$
declare
  wait_end constant timestamptz := clock_timestamp() + interval '10 minutes';
  replaced constant timestamptz := least(transaction_timestamp(),
    (select applied_at + interval '5 minutes' from public.schema_migrations where version = 20261229080403));
  still_open bigint;
  oldest interval;
  named text;
begin
  loop
    select count(*), date_trunc('second', clock_timestamp() - min(xact_start)),
        string_agg(format('process %s, begun at %s, application "%s", %s', pid, date_trunc('second', xact_start), application_name, state),
          '; ' order by xact_start, pid)
      into still_open, oldest, named
    from pg_catalog.pg_stat_activity
    where datname = current_database() and usename = session_user and pid <> pg_backend_pid() and xact_start < replaced
      and split_part(application_name, '/', -1) not in ('pg_dump', 'dispatch-hnsw-freeze');
    exit when still_open = 0;
    if clock_timestamp() >= wait_end then
      raise exception '% open transaction(s) may still work as dispatch_app, the oldest for %: %', still_open, oldest, named
        using hint = 'Start the release again once they have ended. One that does not end by itself ends with select pg_terminate_backend(<process>).';
    end if;
    perform pg_sleep(0.05);
    perform pg_stat_clear_snapshot();
  end loop;
end
$$;
