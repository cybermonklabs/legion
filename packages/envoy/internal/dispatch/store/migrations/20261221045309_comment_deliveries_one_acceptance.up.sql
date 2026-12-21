-- pgmigrate:non-transactional
-- 20261221045309_comment_deliveries_one_acceptance.up.sql
--
-- A comment is taken at most once, whichever of its attempts carried it, as
-- message_deliveries_one_acceptance (0054) holds a message to one take. The take of a direct post
-- writes accepted_at (20261221045308) on one attempt, and this index refuses a second.
--
-- It is built `concurrently`, outside the runner's transaction, because comment_deliveries is
-- written by every mention and every send: a concurrent build takes SHARE UPDATE EXCLUSIVE, which
-- no ordinary read or write waits on. No stored row holds accepted_at, since the release before
-- this one never writes it, so the build meets no two rows of one key. A failed build leaves an
-- INVALID index of this name, which the runner drops with DROP INDEX CONCURRENTLY and builds again
-- on its next attempt or boot; while it stands INVALID it can still refuse a write that repeats a
-- key, so a release that failed so is rolled back with the down file.
create unique index concurrently if not exists comment_deliveries_one_acceptance
    on comment_deliveries (comment_id) where accepted_at is not null;
