-- The migration inserts the check/branches attribute node and its tuples. It
-- updates eight block-type nodes and ten attribute nodes by primary key, and
-- appends their new value tuples. Only migrations write these schema nodes.
-- The updates change schema metadata from 20261201081635, not stored documents.
-- No existing application rows are refused or require a data rewrite.
select 0
