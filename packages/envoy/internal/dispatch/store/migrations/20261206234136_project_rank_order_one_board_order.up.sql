-- 20261206234136_project_rank_order_one_board_order.up.sql — the value of the delivery-rank cutover.
--
-- INFRA-6648 ranks every issue by one board order across projects, and no project has a rank
-- setting: no read of this release takes projects.rank_order. Its one write is the cutover
-- (api/delivery_rank_cutover.go), which, when the server fleet first agrees on a build of this
-- release, makes 'one_board_order' the column's default and stores it in every row. The release
-- before this one (INFRA-7240) still reads the column and refuses to rank by a value it does not
-- know, so from the cutover on a process of that release answers no delivery-rank decision. This
-- migration widens the check 20261201141645 put on the column to take that value beside the two
-- that release knows. The release after this one drops the column.
--
-- The check widens what the table takes and narrows nothing, so it rolls
-- (packages/envoy/cmd/dispatch/README.md, "Database migrations"): the release before this one
-- writes no value (null) and reads the two it knows, which this check still takes. It is dropped
-- without `cascade` and added back `not valid`, which records the check for every row written from
-- now on and reads no stored row: every stored row was written under the narrower check, which no
-- value of it can fail. Each statement is one of the census's catalog-only forms (pgmigrate's
-- catalogOnlyAlterTable), so it is exempt from the table size limit at any size, and holds ACCESS
-- EXCLUSIVE on projects for its catalogue write alone, under the runner's lock_timeout. No row is
-- refused or rewritten, so the census answers 0.
--
-- The rollback is this version's .down.sql, run by hand: it undoes the cutover and narrows the
-- check again.
alter table projects
  drop constraint projects_rank_order_check,
  add constraint projects_rank_order_check
    check (rank_order in ('priority_first', 'board_rank_alone', 'one_board_order')) not valid;
