-- 20261122075823 creates one table, which holds no row, the function that fills it and one trigger
-- after each insert into comment_block_texts, and nothing else: no row is read or rewritten, no row
-- that exists before it can violate anything it adds, since Postgres checks no foreign key of a
-- table it creates, and the trigger runs only on inserts written after it. The SHARE ROW EXCLUSIVE
-- lock the foreign key and the trigger take on comment_block_texts is released with the migration's
-- own transaction, and the migration takes no ACCESS EXCLUSIVE lock on it. The number of existing
-- rows this migration would refuse or rewrite is therefore 0, whatever comment_block_texts holds.
select 0;
