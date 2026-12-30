-- pgmigrate:non-transactional
-- 20261230170002_comments_broadcast_position.up.sql
--
-- The index behind the read of a broadcast's copies: the copies of one broadcast
-- (comments.broadcast_id, 20261230170000) in the order of its recipients (broadcast_position). Its
-- predicate leaves out every comment that is no broadcast's copy, so it holds no row while no code
-- writes one.
--
-- It goes out one release before the reads it serves. On a database whose comments are larger than
-- the run builds in place, the run records the build as owed, and the background job of a process
-- whose roles include `worker` builds it once the process serves (store/background-index-builds.md).
-- So the index stands when a release that writes such copies starts. Until then the one read that
-- can use it, a repeated broadcast that made no message (api.laterBuildBroadcast), reads comments
-- without it where it is owed, and no migration may rely on it.
--
-- It is built `concurrently`, outside the runner's transaction, because comments is written by
-- every comment: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write
-- waits on.
create index concurrently if not exists comments_broadcast_position
    on comments (broadcast_id, broadcast_position) where broadcast_id is not null;
