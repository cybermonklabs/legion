-- 20261206023410_row_security_artifact_retirements.up.sql
-- artifact_retirements follows its artifact_id (class D): document lists, admission and the
-- decisions read consume it under the request viewer.
--
-- The policy is not forced and names no login: the owner, the previous release and read logins
-- keep their access. Only dispatch_app meets the viewer predicate, with the usual all-public
-- fast path. ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes
-- ACCESS EXCLUSIVE on artifact_retirements for the moment it runs, bounded by the runner's
-- lock_timeout and tried again as every lock wait is, and no row is read or rewritten while
-- they apply. The table has a migration of its own because each of these migrations takes at
-- most one lock of SHARE or stronger (plan v140, rd-merge condition 10): the migration holds no
-- table while it waits for another. The role migration still sorts last and grants this table.
-- An image rollback needs no schema rollback.
alter table public.artifact_retirements enable row level security;
create policy viewer on public.artifact_retirements for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_artifact_visible(artifact_retirements.artifact_id))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_artifact_visible(artifact_retirements.artifact_id));
