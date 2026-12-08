-- 20261122100114 creates one table, which holds no row, with its foreign key to refs, one function
-- and one trigger after each insert into refs, and nothing else: no row is read or rewritten, no row
-- that exists before it can violate anything it adds, since Postgres checks no foreign key of a
-- table it creates, and the trigger runs only on inserts written after it. The SHARE ROW EXCLUSIVE
-- locks the foreign key and the trigger's catalogue write take on refs are released with the
-- migration's own transaction, and the migration takes no ACCESS EXCLUSIVE lock on refs. The number
-- of existing rows this migration would refuse or rewrite is therefore 0, whatever refs holds.
select 0;
