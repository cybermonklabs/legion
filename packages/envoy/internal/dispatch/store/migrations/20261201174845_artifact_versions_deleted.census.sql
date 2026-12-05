-- 20261201174845 adds two nullable columns with no default and two check constraints `not valid`
-- to artifact_versions: no row that exists before it can violate anything it adds, since both
-- columns are added null and neither constraint tests an existing row, no row is read or
-- rewritten, and the lock its catalogue write takes on artifact_versions is released with the
-- migration's own transaction.
select 0;
