-- 20261217062943_row_security_agent_sessions.up.sql — row security on public.agent_sessions, in its
-- stored-key form from the start.
--
-- public.agent_sessions is class S of store.RowSecurityClasses, and its entry's Live field records
-- this viewer policy though class S's flip slice has not run yet: the table is new, so no release
-- before reads it under another rule. Its viewer policy is the owner form with the session as the
-- owner of its own row: a row keyed by a project the viewer sees, or a row of no project to a full
-- member and to the session itself (owner read as 'session:' || id, parties as
-- array['session:' || id]). Each reader is called as (select public.<reader>()), which Postgres
-- evaluates once per statement. No request runs as dispatch_app before slice 1c, so no answer
-- changes in this release.
--
-- limited_reader calls public.dispatch_limited_rule_s(id), `select true` until slice 11, and
-- other_roles admits every statement that is not the request role's, so the owner and the read
-- login read and write as they do.
--
-- This enables row security and makes three policies on a table 20261217062942 made, which holds no
-- row the release before wrote. It reads, rewrites and refuses no row. Rollback is an image
-- rollback.
alter table public.agent_sessions enable row level security;
create policy viewer on public.agent_sessions for all to dispatch_app
	using (project_key = any ((select public.dispatch_viewer_projects())::text[])
		or (project_key is null and ((select public.dispatch_viewer_open())
			or array['session:' || id] && (select public.dispatch_viewer_parties())::text[])))
	with check (project_key = any ((select public.dispatch_viewer_projects())::text[])
		or (project_key is null and ((select public.dispatch_viewer_open())
			or array['session:' || id] && (select public.dispatch_viewer_parties())::text[])));
create policy other_roles on public.agent_sessions for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.agent_sessions as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_s(id));
