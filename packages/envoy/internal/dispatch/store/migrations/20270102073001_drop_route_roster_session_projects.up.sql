-- 20270102073001_drop_route_roster_session_projects.up.sql: drops the projects that the listener named for each session.
-- What a session wrote in, reached and used stands in tables of Dispatch's own, and the session rule asks those alone.
--
-- The table refers to route_roster, so the drop takes ACCESS EXCLUSIVE on both. They are locked at once and never waited
-- for: the runner tries again after a refusal.
--
-- No .down.sql: no release at or above the rollback floor reads the table.
set local lock_timeout = '500ms';
lock table public.route_roster, public.route_roster_session_projects in access exclusive mode nowait;
-- legion-envoy-v98.1.0 stopped using route_roster_session_projects.
-- squawk-ignore ban-drop-table
drop table public.route_roster_session_projects;
