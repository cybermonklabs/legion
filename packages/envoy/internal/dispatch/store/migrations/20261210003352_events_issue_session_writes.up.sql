-- pgmigrate:non-transactional
-- replaces: 20261210003352_events_issue_session_writes.up.sql sha256:cc5998b3b2f9713d530d24b6c4a5fac8fd8f365f65c6effc4155d7327eee4cf4
-- replaces: 20261210003352_events_issue_session_writes.up.sql sha256:faf748ccf8fe1963e0e820f6465c8c8854eda35cb4a24069b0d1a1d4abde9268
-- Serves sessionWritesSinceHumanQuery when it counts the session’s writes after the newest event a person wrote.
create index concurrently if not exists events_issue_session_writes
    on events (issue_key, (actor->>'id'), id)
    where actor->>'kind' = 'session' and type in ('message.created', 'comment.created', 'ask.opened') and issue_key is not null;
