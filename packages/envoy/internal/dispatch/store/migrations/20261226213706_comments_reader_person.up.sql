-- pgmigrate:non-transactional
-- The comments whose row reserves them for one person. Each search coverage report first asks whether
-- there is one, and in the usual case the index answers that from no row.
--
-- The key is the id's text because, while something is reserved, the report looks up the comment of
-- each window by the id that the window's own text id holds. The planner may take this index for that
-- lookup, and with the uuid as its key it would read every reserved comment for every window.
create index concurrently if not exists comments_reader_person
    on public.comments ((id::text)) where reader_person is not null;
