-- The read login reads the public rows of ask_followers alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.ask_followers as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("ask_followers"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("ask_followers"."project_key" is null and (false))) and ("ask_followers"."session_id" is null or public.dispatch_read_public_agent("ask_followers"."session_id"))));
