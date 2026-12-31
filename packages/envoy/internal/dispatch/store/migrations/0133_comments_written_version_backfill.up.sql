-- replaces: 0133_comments_written_version_backfill.up.sql sha256:f99b1b3a5808d82e11b6c05086c99fe013c3017b9aaa5b27c1dd17046ac099bd
-- replaces: 0133_comments_written_version_backfill.up.sql sha256:eb3665289947b9d515a30e9b6b8d64c2204506b840b7e39f4f8c1886fb08c73b
-- replaces: 0133_comments_written_version_backfill.up.sql sha256:904da64e6fb55cb173227109c0c1e455677a910413a74749fbb0c1e2790aa5dc
lock table comments in exclusive mode;

update comments c
set written_version = (
  select max(v.number) from artifact_versions v
  where v.artifact_id = c.artifact_id and v.created_at <= c.created_at
)
where c.artifact_id is not null
  and c.anchor is null
  and c.written_version is null
  and exists (
    select 1 from artifact_versions v
    where v.artifact_id = c.artifact_id and v.created_at <= c.created_at
  );
