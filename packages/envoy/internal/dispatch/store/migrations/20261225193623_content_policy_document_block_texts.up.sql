-- Stored-key policies restrict document_block_texts without locking another existing table.
set local lock_timeout = '500ms';
alter table only "public"."document_block_texts" enable row level security;
create policy dispatch_row_security on "public"."document_block_texts" to dispatch_app using (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check (("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."document_block_texts" using (not (select public.dispatch_request_role()));
