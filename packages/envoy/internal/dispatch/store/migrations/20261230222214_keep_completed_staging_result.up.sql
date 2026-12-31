-- Keep the result of a completed staging run while its members wait for a current judgement.
set local lock_timeout = '3s';

alter table merge_bot_staging_pushes add column terminal_result jsonb;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (terminal_result) on public.merge_bot_staging_pushes to dispatch_reader;
end
$$;
