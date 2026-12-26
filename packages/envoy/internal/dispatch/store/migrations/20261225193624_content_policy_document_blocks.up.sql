-- Stored-key policies restrict document_blocks without locking another existing table.
set local lock_timeout = '500ms';
alter table only "public"."document_blocks" enable row level security;
create policy dispatch_row_security on "public"."document_blocks" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."document_blocks" using (not (select public.dispatch_request_role()));
