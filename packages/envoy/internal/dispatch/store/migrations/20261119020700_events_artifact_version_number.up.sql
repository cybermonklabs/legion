-- pgmigrate:non-transactional
-- replaces: 20261119020700_events_artifact_version_number.up.sql sha256:132a906d323d612c7c7cd56f943db985430f6ecba2c662582498fdbbcd962d64
-- replaces: 20261119020700_events_artifact_version_number.up.sql sha256:546ad29e3c1f2ad7ed5a00325f900f083de6d1add4043c5b55ffe0598f99b0b8
-- envoy-dispatch backfill-graph-store reads, for each document and version of each batch of block
-- rows naming no node, the artifact.version event that recorded that version
-- (graphcensus.BlockRowsStatement): an event of that type whose payload names the document in
-- payload->>'artifact_id' and the version in payload->'version'->>'number', the newest such one.
create index concurrently if not exists events_artifact_version_number
    on events ((payload->>'artifact_id'), (payload->'version'->>'number'), id)
    where type = 'artifact.version';
