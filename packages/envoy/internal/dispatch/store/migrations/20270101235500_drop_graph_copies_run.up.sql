-- 20270101235500_drop_graph_copies_run.up.sql: drops the record of the one run of `envoy-dispatch graph-copies`.
--
-- Only that command read and wrote the table, and only while a person ran it. No server names the table, so a release
-- that serves beside this schema goes on as before.
--
-- drop table takes ACCESS EXCLUSIVE on graph_copies_run alone. The wait for it ends after 500 ms, and the runner tries
-- again.
set local lock_timeout = '500ms';

-- legion-envoy-v102.0.0 stopped using graph_copies_run.
-- squawk-ignore ban-drop-table
drop table public.graph_copies_run;
