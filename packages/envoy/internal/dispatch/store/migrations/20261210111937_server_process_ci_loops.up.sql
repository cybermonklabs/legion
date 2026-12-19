-- 20261210111937 creates server_process_ci_loops, which holds one row per server process of a
-- build that registers which program runs Dispatch's three CI loops (the CI reconcile pass, the
-- CI verify loop and the webhook redelivery sweep), keyed by its instance
-- (server_processes.instance): ci_loops, 'dispatch' for a process started with DISPATCH_CI_LOOPS
-- unset or dispatch, which runs them, and 'intake' for one started with DISPATCH_CI_LOOPS=intake,
-- which runs none of them for the repositories the intake processor covers and holds their three
-- locks for as long as it runs (processes.CILoopsDispatch, processes.CILoopsIntake). processes.admit
-- writes the row in the same statement as the process's server_processes row, and deregistration
-- and prune delete both in one statement.
--
-- A live server_processes row with no row here is a process of an earlier build, which runs the
-- loops: a replica under DISPATCH_CI_LOOPS=intake writes the stopped marker of envoy_webhook_redelivery
-- only once no live process runs them (processes.CILoopRunners).
--
-- The table has no foreign key to server_processes: adding one takes SHARE ROW EXCLUSIVE on
-- server_processes, which waits on the heartbeats. Where an earlier build deletes a
-- server_processes row, that process's row here stays, and readers ignore it, since each reads
-- from live server_processes rows. No statement here names server_processes or any other existing
-- table, so the migration takes no lock on one; the release before this one neither reads nor
-- writes the new table, and its registration writes no row in it, so its process reads as one that
-- runs the loops, which it does. The table holds no row at this schema, and the census answers 0.
-- The identifier is the UTC moment this file was created, as every migration past the numbered
-- series is named.
create table server_process_ci_loops (
    instance uuid primary key,
    ci_loops text not null check (ci_loops in ('dispatch', 'intake'))
);
