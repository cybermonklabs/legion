-- pgmigrate:non-transactional
-- replaces: 20261120140004_events_message_state.up.sql sha256:2e91c67be765210ada82b37b771bc31e6e9f804c577658e293522fe12da08d17
-- replaces: 20261120140004_events_message_state.up.sql sha256:d0b3bff60779b7a3948478bf70ca516492b659c9f2a0fbbd0e6807608868ca94
-- replaces: 20261120140004_events_message_state.up.sql sha256:4450b182d33fd34fb69b20fb1317923ca0e36475db29ab9d65065e43b62a8b4f
-- 20261120140004_events_message_state.up.sql: the index on events through which a read at a cut
-- finds the events of each message, built concurrently.
create index concurrently if not exists events_message_state
    on events ((payload->>'id'), id desc) include (created_at)
    where type in ('message.created', 'message.answered', 'message.edited', 'message.deleted');
