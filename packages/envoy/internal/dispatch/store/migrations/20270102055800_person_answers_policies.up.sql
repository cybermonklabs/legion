set local lock_timeout = '3s';
insert into key_fills (table_name) values ('person_answers') on conflict (table_name) do nothing;
alter table only "public"."person_answers" enable row level security;
create policy dispatch_row_security on "public"."person_answers" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."person_answers" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."person_answers" to dispatch_open using (true) with check (true);
