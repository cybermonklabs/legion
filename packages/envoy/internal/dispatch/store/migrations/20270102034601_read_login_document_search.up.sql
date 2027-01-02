-- The read login reads the public rows of document_search alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.document_search as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("document_search"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("document_search"."project_key" is null and ((false) or ("document_search"."owner" is not null and "document_search"."parties" && (array[]::text[])::text[]))))));
