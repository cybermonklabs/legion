-- 20261207062052_project_rank_orders_one_board_order.up.sql — the value of the delivery-rank
-- cutover.
--
-- This release ranks every issue by one board order across projects, and no project has a rank
-- setting. It reads project_rank_orders in the cutover's check (api/delivery_rank_cutover.go,
-- deliveryRankCutoverMade) at each announcer pass that finds the fleet agreeing on its build, and
-- writes the table in each project create, whose row names only project_key and so holds the
-- column's default, and in the cutover. When the server fleet first agrees on a build of this
-- release, the cutover makes 'one_board_order' the column's default, stores it in every row and
-- inserts a row holding it for each project that has none. The release before this one still
-- reads the table and refuses to rank by a value it does not know, so from the cutover on a
-- process of that release answers no delivery-rank decision. This migration widens the check that
-- 20261201141645 put on the column (or 20261206233626, on a database that ran that version's first
-- text) to take that value beside the two that release knows. The table's drop ships no earlier
-- than the release after the one that stops reading and writing it.
--
-- The check widens what the table takes and narrows nothing, so it rolls
-- (packages/envoy/cmd/dispatch/README.md, "Database migrations"): the release before this one
-- writes no value (its create's row holds the column's default, null) and reads the two it knows,
-- which this check still takes. It is dropped without `cascade` and added back `not valid`, which
-- records the check for every row written from now on and reads no stored row: every stored row
-- was written under the narrower check, which no value of it can fail. Both subcommands are of
-- the census's catalog-only forms (pgmigrate's catalogOnlyAlterTable), so the migration is exempt
-- from the table size limit at any size. It names no table but project_rank_orders, so it takes
-- no lock on projects, and it holds ACCESS EXCLUSIVE on that small table for its catalogue write
-- alone, under the runner's lock_timeout. No row is refused or rewritten, so the census answers 0.
--
-- The rollback is this version's .down.sql, run by hand: it puts every project on
-- 'board_rank_alone' and narrows the check.
alter table project_rank_orders
  drop constraint project_rank_orders_rank_order_check,
  add constraint project_rank_orders_rank_order_check
    check (rank_order in ('priority_first', 'board_rank_alone', 'one_board_order')) not valid;
