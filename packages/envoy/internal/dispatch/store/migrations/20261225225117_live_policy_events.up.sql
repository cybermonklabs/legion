-- Live-source policies lock only events.
set local lock_timeout = '500ms';
lock table only "public"."events" in access exclusive mode nowait;
drop policy if exists dispatch_row_security on "public"."events";
drop policy if exists dispatch_other_roles on "public"."events";
drop policy if exists dispatch_own_agent_mark_read on "public"."events";
alter table only "public"."events" enable row level security;
create policy dispatch_row_security on "public"."events" to dispatch_app using (("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."events" using (not (select public.dispatch_request_role()));
create policy dispatch_own_agent_mark_read on "public"."events" for SELECT to dispatch_app using ("type" = 'user_agent_state.updated'
		and ("payload" ->> 'login') = (select public.dispatch_viewer_person()));
