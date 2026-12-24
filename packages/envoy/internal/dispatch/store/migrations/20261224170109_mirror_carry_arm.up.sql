-- 20261224170109_mirror_carry_arm.up.sql
--
-- Arms the mirror: from this migration's commit on, the functions that write the comment side from
-- the message side (20261224170020, 20261224170104) carry a base write of a message whole to its
-- comment, making the twin, as every trigger of a moved post's pairs already stands (20261224170023
-- to 20261224170055, 20261224170106 to 20261224170108). It comes after the last of them, and the
-- copy of the moved posts (store.CopyMovedPosts, a release pass after every migration) makes every
-- other twin: a twin made before a later table's trigger would let the base write that table's
-- comment side for it with no mirror to carry the write, and the copy carries messages to comments
-- only. A message the base writes before this commit has no twin until the copy carries it.
--
-- A base transaction that wrote while the mirror was off holds the arm's key, the advisory lock
-- (x'41524d44'::int, 0) ('ARMD'), shared until it ends. This migration takes the key alone before
-- it sets the row, so it commits only after every such transaction has, and each batch of the
-- copy, whose snapshot comes after this commit, holds each of their writes. The update then takes
-- the one row of mirror_carry_armed, which a writer only reads. Half a second, shorter than
-- deadlock_timeout, bounds the wait for the key and makes this migration give up first with 55P03,
-- having applied nothing,
-- and the runner tries it again within its retry budget (internal/pgmigrate/doc.go). The release
-- before this one reads no row of the table; rolling back past this migration is its .down.sql.
set local lock_timeout = '500ms';

select pg_advisory_xact_lock(x'41524d44'::int, 0);

update mirror_carry_armed set armed = true;
