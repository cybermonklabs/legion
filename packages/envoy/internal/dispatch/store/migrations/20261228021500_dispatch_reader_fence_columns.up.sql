-- The migrations that make these tables have versions before 20261224052013, whose grants name none of their columns.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  if to_regclass('public.legion_fences') is not null then
    grant select (project_key, epoch, raised_at, raised_by) on public.legion_fences to dispatch_reader;
  end if;
  if to_regclass('public.server_process_fence_protocols') is not null then
    grant select (instance, fence_protocol) on public.server_process_fence_protocols to dispatch_reader;
  end if;
  if to_regclass('public.issue_role_holder_revisions') is not null then
    grant select (issue_key, revision, xid) on public.issue_role_holder_revisions to dispatch_reader;
  end if;
end
$$;
