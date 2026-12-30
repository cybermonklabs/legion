-- Keep the successful run a confirmed CI loss replaced until whole coverage is restored.
set local lock_timeout = '3s';

alter table merge_window_verdicts
  add column coverage_revocation jsonb,
  add column check_summary text;

alter table merge_window_post_attempts add column coverage_intent jsonb;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (coverage_revocation, check_summary) on public.merge_window_verdicts to dispatch_reader;
  grant select (coverage_intent) on public.merge_window_post_attempts to dispatch_reader;
end
$$;
