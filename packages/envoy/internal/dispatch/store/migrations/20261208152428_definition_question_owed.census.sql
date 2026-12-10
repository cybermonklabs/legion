-- 20261208152428 adds one not null column to definitions, question_owed, with the constant default
-- false, and a partial index over the rows where it holds true, none of which exists yet: every
-- row takes the default, so it refuses no row and rewrites none.
select 0;
