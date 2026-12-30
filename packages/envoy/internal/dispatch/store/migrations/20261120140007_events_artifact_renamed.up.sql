-- pgmigrate:non-transactional
-- replaces: 20261120140007_events_artifact_renamed.up.sql sha256:8f7bd66aa91028c5bf89a481557f073c76eaad5a03e6e028b8d7fea45c08f9df
-- replaces: 20261120140007_events_artifact_renamed.up.sql sha256:b17194f4770a09201168e2b8e09a8391af5723363abbca1fc22951feaaa814ae
-- replaces: 20261120140007_events_artifact_renamed.up.sql sha256:ed44db752c26fe43d021c994d541ca5a45e4531541751b474ee238085e1dd789
-- 20261120140007_events_artifact_renamed.up.sql: the index on events through which a read at a
-- cut finds the renames of each document, built concurrently.
create index concurrently if not exists events_artifact_renamed
    on events ((payload->'artifact'->>'id'), id)
    where type = 'artifact.renamed';
