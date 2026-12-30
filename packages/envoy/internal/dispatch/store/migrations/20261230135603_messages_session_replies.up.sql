-- pgmigrate:non-transactional
-- Conversation admission walks upward from the named session's own replies.
create index concurrently if not exists messages_session_replies
    on messages ((author->>'id'), id) include (in_reply_to)
    where author->>'kind' = 'session' and in_reply_to is not null;
