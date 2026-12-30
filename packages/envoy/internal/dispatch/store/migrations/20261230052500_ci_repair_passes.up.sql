-- 20261230052500_ci_repair_passes.up.sql
--
-- One row for each pass of the CI repair that sent GitHub a request, written right before that
-- request. A pass first deletes the rows that are 65 minutes old. If 17 are left, it sends GitHub
-- nothing. So the hourly bound of the repair's requests holds across restarts and lease moves.
--
-- The release before this one neither reads nor writes the table, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"): its passes are not
-- counted. The read role (dispatch_reader) reads the column, which holds no credential.
create table ci_repair_passes (
    started_at timestamptz primary key
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (started_at) on public.ci_repair_passes to dispatch_reader;
  end if;
end
$$;
