-- pgmigrate:non-transactional
-- replaces: 20261119020800_events_comment_created_id.up.sql sha256:23a88495c8bdf456d46ca4e12820ac6031d9cdbb341df91b7d6cc2298fd97e8a
-- replaces: 20261119020800_events_comment_created_id.up.sql sha256:5187a3b7fac50c1ddf226f62c80810086f909c037da10ae4dee966efc47b7411
-- Serves graphcensus.CommentRowsStatement, which looks up the first comment.created event for each comment in the backfill batch.
create index concurrently if not exists events_comment_created_id
    on events ((payload->>'id'), id)
    where type = 'comment.created';
