-- A new table, issue_sessions_fill, into which this migration inserts at most one row after an
-- ACCESS SHARE existence check on events: it writes no issue_sessions row and refuses and
-- rewrites nothing already stored. The fill that row stands for runs at boot in committed batches
-- outside every migration transaction (store.FillIssueSessions).
select 0;
