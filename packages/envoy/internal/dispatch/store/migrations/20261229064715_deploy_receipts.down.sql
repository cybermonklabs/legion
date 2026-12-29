-- 20261229064715_deploy_receipts.down.sql
--
-- Removes the receipts, the current pointers and the switch of 20261229064715_deploy_receipts.
-- Every receipt key goes with them: a row a receipt stored stays in deploys as an unkeyed
-- observation. Run it with no process of that release serving.
--
-- After the switch (deploy_current_switch holds a row) the deployment selects the current build by
-- the pointer, and a build before this one selects the greatest (deployed_at, id). The drop returns
-- every pair to that reading, so it is faithful only where the pointer already names the greatest
-- (deployed_at, id). The block refuses while one pair disagrees, and names them. The way through is
-- envoy-dispatch deploy-pointer rollback --reconcile, which sets each disagreeing pair's pointer to
-- that row under the pair's writer lock, the pairs that hold a receipt included (the check and
-- switch modes leave those out); after it reports every pair agreeing, this file drops the tables
-- and the current build of every pair stays where it is.
--
-- The locks come before the read: deploys so no deploy write commits between the comparison and the
-- drop, deploy_current_switch so no switch does.
do $$
declare
	switched timestamptz;
	disagreeing text;
begin
	lock table deploys in share row exclusive mode;
	lock table deploy_current_switch in access exclusive mode;
	lock table deploy_current in access exclusive mode;
	select switched_at into switched from deploy_current_switch;
	if switched is not null then
		select string_agg(pair.repo || ' ' || pair.program || ': pointer ' || pair.deploy_id ||
				', greatest (deployed_at, id) ' || pair.latest, ', ' order by pair.repo, pair.program)
			into disagreeing
		from (
			select current.repo, current.program, current.deploy_id,
				(select id from deploys
					where deploys.repo = current.repo and deploys.program = current.program
					order by deployed_at desc, id desc
					limit 1) as latest
			from deploy_current current
		) pair
		where pair.latest is distinct from pair.deploy_id;
		if disagreeing is not null then
			raise exception 'deploy_current_switch records the switch at %, and the pointer of these pairs is not the row the greatest (deployed_at, id) names, so a drop here would move their current build: %. Run envoy-dispatch deploy-pointer rollback --reconcile with no process of that release serving, until it reports every pair agreeing, then run this file again.', switched, disagreeing;
		end if;
	end if;
	drop table deploy_current_switch;
	drop table deploy_receipts;
	drop table deploy_current;
	delete from schema_migrations where version = 20261229064715;
end
$$;
