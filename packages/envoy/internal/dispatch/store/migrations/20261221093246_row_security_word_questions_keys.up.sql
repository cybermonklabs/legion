-- Install the key constraints without validating the existing heap under the DDL lock.
alter table public.word_questions add constraint word_questions_one_owner check (num_nonnulls(project, owner) = 1) not valid;
