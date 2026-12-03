-- 20261116140001 creates one table, which holds no row, with its foreign key to asks, and nothing
-- else: no row is read or rewritten, and no row that exists before it can violate anything it
-- adds, since Postgres checks no foreign key of a table it creates. The SHARE ROW EXCLUSIVE lock
-- the foreign key takes on asks is released with the migration's own transaction, and the
-- migration takes no ACCESS EXCLUSIVE lock on asks. The number of existing rows this migration
-- would refuse or rewrite is therefore 0, whatever asks holds.
select 0;
