-- Validate the keys before the policy uses them.
alter table public.word_questions validate constraint word_questions_one_owner;
