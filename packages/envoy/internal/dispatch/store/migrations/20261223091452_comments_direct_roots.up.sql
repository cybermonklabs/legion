-- pgmigrate:non-transactional
-- 20261223091452_comments_direct_roots.up.sql
--
-- The index behind the reads of one person's own direct conversations: the root post of each
-- direct conversation (comments.direct_session_id, 20261223091005) that a person wrote, by the
-- person's lower-cased login and then the conversation's session. The Inbox's Agent rows and the
-- count of a session's replies the person has not read start from these roots
-- (api/replies_agent.go, api/unread_replies.go), as the release before this one starts them from
-- messages_direct_roots (0051), and a moved conversation's root is the comment with its message's
-- id. The predicate is those reads' own, so the index holds no comment of an issue or a document,
-- no reply and no root that a session wrote; without it each read walks
-- comments_direct_session_created, every post of every direct conversation.
--
-- It is built `concurrently`, outside the runner's transaction, because comments is written by
-- every comment: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write
-- waits on. A failed build leaves an INVALID index of this name, which the runner drops with DROP
-- INDEX CONCURRENTLY and builds again on its next attempt or boot. The release before this one
-- does not read it, so rolling back past it is an image rollback alone.
create index concurrently if not exists comments_direct_roots
    on comments (lower(author->>'id'), direct_session_id)
    where direct_session_id is not null and reply_to is null and author->>'kind' = 'user';
