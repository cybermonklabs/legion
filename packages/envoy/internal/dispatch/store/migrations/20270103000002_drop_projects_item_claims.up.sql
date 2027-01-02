-- 20270103000002_drop_projects_item_claims.up.sql
--
-- The claims of a pull request read no setting of a project, so this trigger does nothing. Its drop takes ACCESS EXCLUSIVE on
-- projects, which every request reads, for a change of the catalog alone. At each try the migration waits half a second at
-- most for that table and locks no other.
--
-- No .down.sql: no release at or above the rollback floor needs the trigger.
set local lock_timeout = '500ms';
lock table public.projects in access exclusive mode;
drop trigger projects_item_claims_update on public.projects;

-- legion-envoy-vRECORD-CODE stopped using projects_item_claims.
-- squawk-ignore ban-drop-function
drop function public.projects_item_claims();
