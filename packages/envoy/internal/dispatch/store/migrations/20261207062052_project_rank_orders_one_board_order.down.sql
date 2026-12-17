-- 20261207062052_project_rank_orders_one_board_order.down.sql
--
-- The rollback an operator runs by hand, before Dispatch goes back to the release before this
-- migration's, which reads project_rank_orders, answers no delivery-rank decision for a project
-- whose value it does not know, and reads a null or a missing row as priority_first. It puts every
-- project on 'board_rank_alone' and narrows the check; it does not undo the cutover, so a project
-- that ranked priority_first before the cutover ranks board_rank_alone after the script. It drops
-- the column default the cutover set, so a project created after the script holds null, as that
-- release creates it. It stores 'board_rank_alone' wherever a row holds 'one_board_order' and
-- inserts a row holding 'board_rank_alone' for each project that has none, so that release ranks
-- every project that exists by board rank alone, inside each project. It narrows the check back to
-- the two values that release knows, as 20261201141645 made it. It keeps this migration's version
-- row: that row and the narrowed check are the rollback's record, which a restart honours.
--
-- A process of this migration's release that still serves tries the cutover again at its next
-- look, every 5 seconds, reads this narrowed check from the catalogue and refuses, changing
-- nothing, on an empty database too. A process of this migration's release that restarts after
-- the script applies nothing at its boot, since the version is recorded, so the check stays
-- narrowed, and the cutover of its build refuses too, as long as the fleet's latest announced
-- agreement (server_build_announcements) is on that build; a later agreement on another build, the
-- release before's or another build of this release, ends the hold. The release before boots on the
-- row, which names a version its set does not hold (pgmigrate.Reconcile leaves such a row as it
-- is). Once that release has served alone, its agreement announced, the next agreement of the
-- fleet on a build of this release widens the check again, with this migration's own text, and
-- makes the cutover again (api/delivery_rank_cutover.go).
--
-- It is one statement, so its changes are one transaction however it is run. The table lock comes
-- first, so no project create inserts its row between the drop of the default and the narrowed
-- check, and its wait is bounded: a long transaction on project_rank_orders fails the rollback,
-- which changes nothing and is run again. It reads projects with a reader's ACCESS SHARE alone.
do $$
begin
	perform set_config('lock_timeout', '5s', true);
	lock table project_rank_orders in access exclusive mode;
	alter table project_rank_orders alter column rank_order drop default;
	update project_rank_orders set rank_order = 'board_rank_alone' where rank_order = 'one_board_order';
	insert into project_rank_orders (project_key, rank_order)
	select p.key, 'board_rank_alone' from projects p
	where not exists (select from project_rank_orders r where r.project_key = p.key);
	alter table project_rank_orders
	  drop constraint project_rank_orders_rank_order_check,
	  add constraint project_rank_orders_rank_order_check check (rank_order in ('priority_first', 'board_rank_alone'));
end $$;
