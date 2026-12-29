-- 20261229064715_deploy_receipts.down.sql
--
-- Removes the receipts, the current pointers and the switch of 20261229064715_deploy_receipts.
-- Every receipt key goes with them: a row a receipt stored stays in deploys as an unkeyed
-- observation. Run it with no process of that release serving.
--
-- It runs only before the switch (envoy-dispatch deploy-pointer switch), and refuses once
-- deploy_current_switch holds a row. Before the switch no pair holds a receipt and every server
-- reads current by the greatest (deployed_at, id), so the drop changes no answer. After it, the
-- tables are the deployment's current build and its keyed readback, and an image that selects
-- current by the greatest (deployed_at, id) is not a supported rollback target: roll forward to a
-- build that reads the pointer and serves the keyed readback instead.
--
-- The locks come before the read, so a switch that commits while this file waits for them is
-- seen and refused, not dropped.
do $$
declare
	switched timestamptz;
begin
	lock table deploy_current_switch in access exclusive mode;
	lock table deploy_receipts in access exclusive mode;
	lock table deploy_current in access exclusive mode;
	select switched_at into switched from deploy_current_switch;
	if switched is not null then
		raise exception 'deploy_current_switch records the switch at %, so this deployment reads its current builds from deploy_current and serves keyed receipt readback from deploy_receipts, and a build that selects current by the greatest (deployed_at, id) is not a supported rollback target. Nothing was dropped. Roll forward to a build that reads the pointer instead.', switched;
	end if;
	drop table deploy_current_switch;
	drop table deploy_receipts;
	drop table deploy_current;
	delete from schema_migrations where version = 20261229064715;
end
$$;
