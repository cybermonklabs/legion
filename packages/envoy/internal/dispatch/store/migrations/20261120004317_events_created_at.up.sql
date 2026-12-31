-- pgmigrate:non-transactional
-- replaces: 20261120004317_events_created_at.up.sql sha256:6e7c7c16b3ca08085116300edec21f1a643ae307190f9ce6bb6a0ba09137a055
-- replaces: 20261120004317_events_created_at.up.sql sha256:f67b170668c5490906dea07506aed0d40fed4b1e93e4db0f6dd0282200191225
-- replaces: 20261120004317_events_created_at.up.sql sha256:b0d997199cd4273648c04c6df0a75c6f3fd9931fdaf49023d64e7a42fa2ef12c
-- 20261120004317_events_created_at.up.sql: the index on events through which a page of an event
-- log at a cut finds where to stop, built concurrently.
create index concurrently if not exists events_created_at
    on events (created_at, id);
