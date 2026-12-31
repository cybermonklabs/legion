-- pgmigrate:non-transactional
-- 20261230170100_comments_direct_roots.up.sql
--
-- The index behind the reads of one person's own direct conversations: the root post of each
-- direct conversation (comments.direct_session_id, 20261230170000) that a person wrote, by the
-- person's lower-cased login and then the conversation's session. It is to comments what
-- messages_direct_roots (0051) is to messages, from which the Inbox's Agent rows and the count of a
-- session's replies the person has not read start. The predicate holds no comment of an issue or a
-- document, no reply and no root that a session wrote. Without it such a read walks
-- comments_direct_session_created, every post of every direct conversation.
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
create index concurrently if not exists comments_direct_roots
    on comments (lower(author->>'id'), direct_session_id)
    where direct_session_id is not null and reply_to is null and author->>'kind' = 'user';
