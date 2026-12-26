-- pgmigrate:non-transactional
-- The asks whose row reserves them for one person. Each search coverage report first asks whether
-- there is one, and in the usual case the index answers that from no row.
--
-- The key is the id's text for the reason that comments_reader_person gives.
create index concurrently if not exists asks_reader_person
    on public.asks ((id::text)) where reader_person is not null;
