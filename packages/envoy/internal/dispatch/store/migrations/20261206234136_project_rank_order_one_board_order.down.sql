-- 20261206234136_project_rank_order_one_board_order.down.sql
--
-- The rollback an operator runs by hand, before Dispatch goes back to the release before
-- INFRA-6648 (INFRA-7240), which reads projects.rank_order and answers no delivery-rank decision
-- for a project whose value it does not know. It undoes the delivery-rank cutover and this
-- migration together: it drops the column default the cutover set, stores 'board_rank_alone'
-- wherever a row holds 'one_board_order', so that release ranks by board rank alone inside each
-- project, and narrows the check back to the two values that release knows, as 20261201141645
-- made it. It then deletes this migration's version row, so the next boot of a release that
-- carries the migration widens the check again, and the next agreement of the fleet on such a
-- build makes the cutover again.
--
-- A process of INFRA-6648's release that still serves tries the cutover again at its next look,
-- every 5 seconds, and the narrowed check refuses that cutover's write, which rolls the whole
-- cutover back, until the release before serves alone.
--
-- It is one statement, so its changes are one transaction however it is run. The table lock comes
-- first, so no project is inserted with the default between the update and the check, and its
-- wait is bounded: a long transaction on projects fails the rollback, which changes nothing and is
-- run again.
do $$
begin
	perform set_config('lock_timeout', '5s', true);
	lock table projects in access exclusive mode;
	alter table projects alter column rank_order drop default;
	update projects set rank_order = 'board_rank_alone' where rank_order = 'one_board_order';
	alter table projects
	  drop constraint projects_rank_order_check,
	  add constraint projects_rank_order_check check (rank_order in ('priority_first', 'board_rank_alone'));
	delete from schema_migrations where version = 20261206234136;
end $$;
