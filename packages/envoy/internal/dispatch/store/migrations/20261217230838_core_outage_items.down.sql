-- 20261217230838_core_outage_items.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261217230838 serving: the release before it reads none of what this drops. A row of
-- core_outage_items is the record of the outage issue the route opened for a project's item, and a
-- row of core_outage_effects the record that an obligation's join or the end was applied once; the
-- issues and their comments stay in issues and comments, which this keeps. Without the records, a
-- release that carries the migration would open a second outage issue for a project that has one
-- open, and comment an obligation a second time. So while either table holds a row this refuses,
-- naming why, and changes nothing: rolling back past 20261217230838 is an image rollback alone
-- (the .up.sql's header). On empty tables it drops both and deletes the migration's version row,
-- so a release that carries it applies it again at its next boot with DISPATCH_MIGRATE_STEP off,
-- or its next `envoy-dispatch migrate` with it on.
-- It is one statement, so the check, the drops and the delete are one transaction however it is
-- run, and a refusal leaves both tables and the version row; the locks keep a row from landing
-- between the check and the drops.
do $$
declare
	items bigint;
	effects bigint;
begin
	lock table core_outage_items, core_outage_effects in access exclusive mode;
	select count(*) into items from core_outage_items;
	select count(*) into effects from core_outage_effects;
	if items > 0 or effects > 0 then
		raise exception using
			errcode = 'object_not_in_prerequisite_state',
			message = format(
				'20261217230838_core_outage_items.down.sql refuses: core_outage_items holds %s '
				'outage item(s) and core_outage_effects %s applied effect(s), and the outage issues and '
				'their comments stay, so dropping the tables would let a release that carries '
				'20261217230838 open a second outage issue for a project that has one open and comment '
				'an obligation a second time. Nothing was changed; roll back past 20261217230838 with '
				'the image alone.',
				items, effects);
	end if;
	drop table core_outage_effects;
	drop table core_outage_items;
	delete from schema_migrations where version = 20261217230838;
end $$;
