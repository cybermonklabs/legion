-- 20261203020029 adds one `not null` column with a constant default to artifacts: the default is
-- recorded in the catalog and no row is read or rewritten, and the lock its catalogue write takes
-- on artifacts is released with the migration's own transaction.
select 0;
