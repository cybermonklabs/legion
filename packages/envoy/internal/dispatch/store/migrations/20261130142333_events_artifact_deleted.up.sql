-- pgmigrate:non-transactional
-- replaces: 20261130142333_events_artifact_deleted.up.sql sha256:519ac5d386e0f6da4230fa8f9150f5d804f9043e75afd5dd5487ee01b4802670
-- replaces: 20261130142333_events_artifact_deleted.up.sql sha256:b4bb1396862147d64a5529b69beb01b58adfc91c7277c20f44fa488f7352b421
-- 20261130142333_events_artifact_deleted.up.sql: the index on events through which a read at a
-- cut finds whether each document was deleted at the cut, built concurrently.
create index concurrently if not exists events_artifact_deleted
    on events ((payload->'artifact'->>'id'), id)
    where type in ('artifact.removed', 'artifact.restored');
