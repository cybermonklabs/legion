-- 20261229064715_deploy_receipts.down.sql
--
-- Removes the receipts, the current pointers and the switch of 20261229064715_deploy_receipts.
-- Every receipt key goes with them: a row a receipt stored stays in deploys as an unkeyed
-- observation. Run it only with no process of that release serving, and only before the switch
-- (deploy_current_switch holds no row): after it, a build that selects current by the greatest
-- (deployed_at, id) can name another row than the pointer. The block refuses the drop once the
-- switch has run, so that reading of the current build cannot come back silently.
do $$
declare
	switched timestamptz;
begin
	select switched_at into switched from deploy_current_switch;
	if switched is not null then
		raise exception 'deploy_current_switch records the switch at %, so this deployment selects the current build by the pointer: a drop here would return it to the greatest (deployed_at, id). Delete that row with psql once no process of the release serves, then run this file again.', switched;
	end if;
	drop table deploy_current_switch;
	drop table deploy_receipts;
	drop table deploy_current;
	delete from schema_migrations where version = 20261229064715;
end
$$;
