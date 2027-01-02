-- The read login reads the public rows of legion_event_cursors alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.legion_event_cursors as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("legion_event_cursors"."project" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("legion_event_cursors"."project" is null and (false)))));
