-- pgmigrate:non-transactional
-- replaces: 20261120004316_events_ask_state.up.sql sha256:2926fef4356e3ba427d5c2fb7395638596b4782e1a7fdbd84710a82ad34e1073
-- replaces: 20261120004316_events_ask_state.up.sql sha256:c8c5d4954a8f1e0f2ebdbc8d6d6ed726532dccec117be2c211a9ff0ad78de22d
-- replaces: 20261120004316_events_ask_state.up.sql sha256:131fd3f971eb36c33c2b99213d8cedbefd10a3085168b1f509e73c8ad48df223
-- replaces: 20261120004316_events_ask_state.up.sql sha256:a98c6f0d37510a6bd59f75ce41178e56894eec17d567ffe3afca432d22ba99f0
-- 20261120004316_events_ask_state.up.sql: the index on events through which a read at a cut
-- finds the state of each ask, built concurrently.
create index concurrently if not exists events_ask_state
    on events ((payload->>'id'), id desc) include (created_at)
    where type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and created_at is not null;
