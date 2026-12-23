-- pgmigrate:non-transactional
-- 20261223091007_comments_broadcast_position.up.sql
--
-- The index behind the read of a broadcast's copies: the copies of one broadcast
-- (comments.broadcast_id, 20261223091005) in the order of its recipients (broadcast_position).
-- A replay of a broadcast probes it by broadcast_id, so the name is one that reader relies on. Its
-- predicate leaves out every comment that is no broadcast's copy, which is every comment the
-- release before this one writes.
--
-- It is built `concurrently`, outside the runner's transaction, because comments is written by
-- every comment: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write
-- waits on. A failed build leaves an INVALID index of this name, which the runner drops with DROP
-- INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists comments_broadcast_position
    on comments (broadcast_id, broadcast_position) where broadcast_id is not null;
