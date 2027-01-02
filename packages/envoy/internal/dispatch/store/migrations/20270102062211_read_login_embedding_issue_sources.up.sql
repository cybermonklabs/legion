-- The read login reads the public rows of embedding_issue_sources alone while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.embedding_issue_sources') is null then
    return;
  end if;
  create policy dispatch_read_login on public.embedding_issue_sources as restrictive for select to dispatch_reader, dispatch_row_limited
    using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("embedding_issue_sources"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("embedding_issue_sources"."project_key" is null and (false)))));
end
$$;
