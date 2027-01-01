-- pgmigrate:non-transactional
-- replaces: 20261120140003_events_comment_state.up.sql sha256:fc32ca4de82a78e611d6976e8440f6287aaa9591d6b8711aa45bece0e5c21e21
-- replaces: 20261120140003_events_comment_state.up.sql sha256:48f037dbadb0d6facb8703da3bac7d8170df4a56e7b57eb74e38bc2f3baa4a3a
-- replaces: 20261120140003_events_comment_state.up.sql sha256:863b9efc8e3e33317b1fb496a062dc5806af3b8154aec93bf031b0459a0f7f81
-- 20261120140003_events_comment_state.up.sql: the index on events through which a read at a cut
-- finds the events of each comment, built concurrently.
create index concurrently if not exists events_comment_state
    on events ((payload->>'id'), id desc) include (created_at)
    where type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected');
