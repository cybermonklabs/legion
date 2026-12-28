-- A transaction that was open when dispatch_role_for_build was replaced keeps the role that it began with, so it would
-- meet the rights and policies of later files as dispatch_app. No connection says whether it serves a request, so this
-- waits for each open transaction of the login. It goes on after 30 s, the server's bound on one statement: a few
-- requests that fail cost less than a release that stops. The warning then says how many it went past, and names no
-- query, whose text can hold private words.
do $$
declare
  wait_end constant timestamptz := clock_timestamp() + interval '30 seconds';
  still_open bigint;
  oldest interval;
begin
  loop
    select count(*), date_trunc('second', clock_timestamp() - min(xact_start)) into still_open, oldest
    from pg_catalog.pg_stat_activity
    where datname = current_database() and usename = session_user
      and pid <> pg_backend_pid() and xact_start < transaction_timestamp();
    exit when still_open = 0;
    if clock_timestamp() >= wait_end then
      raise warning 'the release goes on past % open transaction(s) that may still work as dispatch_app; the oldest is open for %',
        still_open, oldest;
      exit;
    end if;
    perform pg_sleep(0.05);
    perform pg_stat_clear_snapshot();
  end loop;
end
$$;
