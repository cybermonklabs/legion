-- A changed event must find the word questions made from it without scanning other questions.
--
-- The build holds back each write to the table, for a moment: production had 31 rows there on 30 December 2026.
-- A table of a million rows needs create index concurrently, in a file of its own.
set local lock_timeout = '500ms';
-- squawk-ignore require-concurrent-index-creation
create index word_questions_event
    on public.word_questions (event_id) where source = 'event';
