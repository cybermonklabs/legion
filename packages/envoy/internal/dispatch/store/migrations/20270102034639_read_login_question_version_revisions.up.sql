-- The read login reads the public rows of question_version_revisions alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.question_version_revisions as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("question_version_revisions"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("question_version_revisions"."project_key" is null and ((false) or ("question_version_revisions"."owner" is not null and "question_version_revisions"."parties" && (array[]::text[])::text[]))))));
