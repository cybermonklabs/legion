-- The bot lands a staging whose configured report job failed alone, and records the failed run as
-- the cause. These two columns keep which job failed and how it ended, so a reader of the causes
-- sees why a red run landed. Both are empty for every other cause.
--
-- Expand only: two nullable columns with no default, so the table is not rewritten and no existing
-- row is read or locked beyond the catalogue update. An older build writes and reads the other
-- columns as before.
alter table merge_bot_run_causes
    add column report_job text,
    add column report_conclusion text;

-- dispatch_reader reads both columns: they name a workflow job and its conclusion, and hold no
-- credential. A server that has not run 20261224052013, which makes the role, may have no such role.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (report_job, report_conclusion) on public.merge_bot_run_causes to dispatch_reader;
  end if;
end
$$;
