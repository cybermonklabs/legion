-- 20261130142332 adds two nullable columns with no default and one check constraint `not valid`
-- to artifacts: no row that exists before it can violate anything it adds, since both columns
-- are added null and the constraint tests no existing row, no row is read or rewritten, and the
-- lock its catalogue write takes on artifacts is released with the migration's own transaction.
select 0;
