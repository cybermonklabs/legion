-- Every statement of the migration is catalog-only: a set of lock_timeout, create table, create
-- index on a table it creates, create function in plpgsql or sql, and create trigger, which runs
-- only on later writes. It reads no existing row and writes none, whatever the size of embeddings
-- and artifacts, so nothing can refuse or be rewritten.
select 0;
