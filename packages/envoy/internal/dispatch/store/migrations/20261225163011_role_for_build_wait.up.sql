-- A transaction that was open when dispatch_role_for_build was replaced keeps the role that it began with, so it would
-- meet the next files' rights and policies as dispatch_app. No connection says whether it serves a request, so this
-- waits for each open transaction of the login. It goes on after 30 s, the server's bound on one statement: a few
-- requests that fail cost less than a release that stops.
do $$
declare
  wait_end constant timestamptz := clock_timestamp() + interval '30 seconds';
begin
  while clock_timestamp() < wait_end and exists (
    select from pg_catalog.pg_stat_activity
    where datname = current_database() and usename = session_user
      and pid <> pg_backend_pid() and xact_start < transaction_timestamp()
  ) loop
    perform pg_sleep(0.05);
    perform pg_stat_clear_snapshot();
  end loop;
end
$$;
