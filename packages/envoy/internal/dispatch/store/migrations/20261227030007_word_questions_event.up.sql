-- A changed event must find the word questions made from it without scanning other questions.
set local lock_timeout = '500ms';
create index word_questions_event
    on public.word_questions (event_id) where source = 'event';
