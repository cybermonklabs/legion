-- pgmigrate:non-transactional
create index concurrently if not exists comments_artifact_created
  on comments (artifact_id, created_at, id)
  where artifact_id is not null;
