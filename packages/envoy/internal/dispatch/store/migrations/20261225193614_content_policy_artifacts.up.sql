-- Stored-key policies restrict artifacts without locking another existing table.
set local lock_timeout = '500ms';
alter table only "public"."artifacts" enable row level security;
create policy dispatch_row_security on "public"."artifacts" to dispatch_app using (("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("subject_project" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."artifacts" using (not (select public.dispatch_request_role()));
