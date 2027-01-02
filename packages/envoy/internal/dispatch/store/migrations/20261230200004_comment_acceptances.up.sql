-- 20261230200004_comment_acceptances.up.sql
--
-- The comments a session took, one row each: a comment is taken at most once, whichever of its
-- attempts carried it, as message_deliveries_one_acceptance (0054) holds a message to one take. The
-- take of a direct post inserts the comment's row in the transaction that writes accepted_at
-- (20261230200003) on the attempt, so the primary key refuses a second take. The bridge
-- (20261230200104) inserts the row for each accepted attempt of a message, also one that the release
-- before accepts later, so the table holds exactly the comments with an accepted attempt.
--
-- A table and not a unique index over comment_deliveries: the table is empty when it is made, so
-- its key is built at once in this migration's transaction, where an index over the stored attempts,
-- which every mention and every send writes, would have to be built concurrently, outside it.
--
-- The foreign key to comments deletes the row with its comment. Creating the table takes ACCESS
-- EXCLUSIVE on the new table alone, which no other transaction can see yet, and the foreign key
-- takes SHARE ROW EXCLUSIVE on comments, which holds every write of comments and no read for the
-- moment of the catalog write. Half a second, shorter than deadlock_timeout, makes this migration
-- give up first with 55P03, having applied nothing, and the runner tries it again within its retry
-- budget (pgmigrate.RetryLockTimeouts). The release before this one neither reads nor writes the
-- table. Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create table comment_acceptances (
  comment_id uuid primary key references comments (id) on delete cascade
);
