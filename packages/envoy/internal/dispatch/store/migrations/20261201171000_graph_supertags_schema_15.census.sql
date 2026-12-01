-- The migration updates eight block-type nodes and nine attribute nodes by
-- primary key and appends their new value tuples. Only migrations write these
-- schema nodes. No application rows are refused or require a rewrite.
select 0
