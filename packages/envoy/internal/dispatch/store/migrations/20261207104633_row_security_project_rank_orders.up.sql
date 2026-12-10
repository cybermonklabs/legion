-- 20261207104633_row_security_project_rank_orders.up.sql — row security on the project's
-- delivery-rank setting (class P, store.RowSecurityProject).
--
-- project_rank_orders has its own project_key, so each row passes the same project rule as
-- project_access: the key is one the viewer sees, read once per statement, or dispatch_sees_project
-- admits it. deliveryrank.Load reads the requested project's setting and rankInputs reads each
-- visible input project's setting. The API's project lists and loadProject read it through
-- deliveryrank.SettingJoin; asof.projectRankOrdersShadow reads it and its events at a cut. Those
-- reads stay under the caller's viewer, so an input from an unseen project is absent from rank.
-- The project create inserts its new setting as owner in its own transaction: a limited member's
-- viewer was resolved before that project existed and does not yet list it. No route writes a
-- setting value. The carry migration (20261206233626) writes old settings as the owner.
--
-- The table gets row security, not forced, and one viewer policy, for all commands and to public.
-- USING and WITH CHECK have the same arms: not the request role, the all-public open-viewer fast
-- path, or the project rule. The owner bypasses row security and other roles pass the first arm.
-- The policy names no role and sorts before 20261209203104_dispatch_app_role, which stays last.
--
-- This migration locks only this table at SHARE or stronger (plan rd-merge condition 10).
-- The table is new in this deploy on the production database, so no reader of the release before
-- holds it; the runner's 5 s lock_timeout applies unchanged.
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change only the catalog, so the census answers 0:
-- no existing row is read, rewritten or refused. Rollback is an image rollback.

alter table public.project_rank_orders enable row level security;
create policy viewer on public.project_rank_orders for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (project_rank_orders.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(project_rank_orders.project_key)))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (project_rank_orders.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(project_rank_orders.project_key)));
