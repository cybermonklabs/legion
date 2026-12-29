-- pgmigrate:non-transactional
-- replaces: 20261119020700_events_artifact_version_number.up.sql sha256:132a906d323d612c7c7cd56f943db985430f6ecba2c662582498fdbbcd962d64
-- replaces: 20261119020700_events_artifact_version_number.up.sql sha256:546ad29e3c1f2ad7ed5a00325f900f083de6d1add4043c5b55ffe0598f99b0b8
create index concurrently if not exists events_artifact_version_number
    on events ((payload->>'artifact_id'), (payload->'version'->>'number'), id)
    where type = 'artifact.version';
