-- 20261217063007_rls_key_word_questions.up.sql — word_questions' owner and parties, for a row of
-- no project.
--
-- word_questions keeps its own project column as its key. A row of no project is owned instead:
-- by `person:<person>`, who is its one party, or by `deployment`, which no party reads, where person
-- is null. The key trigger word_questions_keys sets owner and parties on each insert, and on an
-- update of project or person (dispatch_keys_of_word_question, 20261217062945), and leaves both null
-- on a row with a project, so every row written from this migration on is keyed by its own insert;
-- store.FillKeys owns the rows of no project stored before it. The check num_nonnulls(project,
-- owner) = 1 lands in flip slice 2, after its guard reads the fill done.
--
-- Catalog changes alone: neither column has a default, so each add writes one pg_attribute row
-- under a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no
-- row. It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.word_questions add column owner text;
alter table public.word_questions add column parties text[];
create trigger word_questions_keys before insert or update of project, person on public.word_questions
	for each row execute function public.dispatch_keys_of_word_question();
