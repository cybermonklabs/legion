-- pgmigrate:non-transactional
-- replaces: 20261111002444_events_person_words_with_declines.up.sql sha256:621d20ecbb87731e3c3e7ff505d917fd150efe4cfa2782a4ea1415be6b382f09
-- replaces: 20261111002444_events_person_words_with_declines.up.sql sha256:a802742dd108328773d78a46f466f2a7275cdfe4a07eb80c3b974187285ce513
-- replaces: 20261111002444_events_person_words_with_declines.up.sql sha256:401f04241a38b4f88c99174ea3d1e9e661b41ae14c2aab3def57a5bde51a0b42
-- replaces: 20261111002444_events_person_words_with_declines.up.sql sha256:ae992c0d4de857d9829780bb5ae36c03fe32565a71006f7e2ea9767948edd591
-- GET /api/v1/agents/{session_id}/answers (sessionanswers.List) now reads a fifth type beside the
-- four that carry a person's words to a session: ask.resolved, of which it lists the declines, an
-- ask a person chose not to answer. events_person_words (0145) is partial on the other four, so a
-- read of five types cannot use it at all and would scan events. This index is that one widened:
-- the same key and the same actor test, over the five types the read names, so the planner reads
-- only the window's human events of those types through it and filters published_destinations on
-- those rows, exactly as it did through 0145.
create index concurrently if not exists events_person_words_with_declines on events (created_at desc, id desc)
  where actor->>'kind' = 'user'
    and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved');
