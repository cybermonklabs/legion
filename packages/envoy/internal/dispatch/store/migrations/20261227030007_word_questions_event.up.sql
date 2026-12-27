-- pgmigrate:non-transactional
-- A changed event must find the word questions made from it without scanning other questions.
create index concurrently if not exists word_questions_event
    on public.word_questions (event_id) where source = 'event';
