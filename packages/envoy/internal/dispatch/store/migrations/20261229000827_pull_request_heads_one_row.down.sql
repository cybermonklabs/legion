-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Run it only once no server of a release that names this index as
-- a conflict target serves: such a server cannot write a head without it (SQLSTATE 42P10). An image
-- rollback needs no drop, since an older release writes beside the index. After a failed build it
-- also removes the INVALID index, through which Postgres can go on refusing a write. The migration's
-- version stays recorded, so no boot builds the index again: before a release that names the index is
-- deployed after this script, run the statement of the .up.sql by hand.
drop index concurrently if exists pull_request_heads_one_row;
