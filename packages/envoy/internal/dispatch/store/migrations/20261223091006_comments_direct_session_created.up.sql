-- pgmigrate:non-transactional
-- 20261223091006_comments_direct_session_created.up.sql
--
-- The index behind the list of a session's direct posts: the posts of the conversations of one
-- session (comments.direct_session_id, 20261223091005) in the order they were written. Its
-- predicate leaves out every comment of an issue or a document, which is every comment the
-- release before this one writes, so the index holds the direct posts alone.
--
-- It is built `concurrently`, outside the runner's transaction, because comments is written by
-- every comment: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write
-- waits on. A failed build leaves an INVALID index of this name, which the runner drops with DROP
-- INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists comments_direct_session_created
    on comments (direct_session_id, created_at) where direct_session_id is not null;
