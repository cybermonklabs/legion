-- pgmigrate:non-transactional
-- replaces: 20261121160853_events_post_text_changes.up.sql sha256:63da849b297b93747b5c83a1fe0f8b2974016165d4711ea113bab222b5fe2160
-- replaces: 20261121160853_events_post_text_changes.up.sql sha256:8c0d5f2b6a9037cd11c74d8ca8a13ed57aa037096c2f498d0ded4615c8f0b570
-- replaces: 20261121160853_events_post_text_changes.up.sql sha256:66ae0927f93371d2c29ee2d90c5f1af4b6d90835bc0bd1a42c78bbaab2a6b923
-- Serves textversions.rereadBatch, which reads comment and message edit and delete events in id order.
create index concurrently if not exists events_post_text_changes on events (id)
  where type in ('comment.deleted', 'comment.edited', 'message.deleted', 'message.edited');
