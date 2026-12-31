-- pgmigrate:non-transactional
-- 20261230170001_comments_direct_session_created.up.sql
--
-- The index behind the list of a session's direct posts: the posts of the conversations of one
-- session (comments.direct_session_id, 20261230170000) in the order they were written. Its
-- predicate leaves out every comment of an issue or a document, so the index holds the direct posts
-- alone, and none while no code writes one.
--
-- It goes out one release before the reads it serves. On a database whose comments are larger than
-- the run builds in place, the run records the build as owed, and the background job of a process
-- whose roles include `worker` builds it once the process serves (store/background-index-builds.md).
-- So the index stands when a release that reads it starts, once that job has built it. Until then no
-- read depends on it, and no migration may rely on it.
--
-- It is built `concurrently`, outside the runner's transaction, because comments is written by
-- every comment: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write
-- waits on.
create index concurrently if not exists comments_direct_session_created
    on comments (direct_session_id, created_at) where direct_session_id is not null;
