-- Replica and logical-apply roster writes must maintain the session projection that access reads.
-- This transaction takes route_roster's trigger lock alone under the rolling-writer wait bound.
set local lock_timeout = '500ms';
alter table public.route_roster enable always trigger route_roster_session_projects_sync;
