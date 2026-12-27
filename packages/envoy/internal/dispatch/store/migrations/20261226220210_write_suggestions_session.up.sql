-- pgmigrate:non-transactional
-- A session's first use must find the suggestions that name it without reading unrelated suggestions.
create index concurrently if not exists write_suggestions_session
    on public.write_suggestions (suggested_id) where suggested_kind = 'session';
