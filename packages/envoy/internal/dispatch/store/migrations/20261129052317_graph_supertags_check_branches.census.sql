-- The migration inserts check/branches and its tuples. It updates the five block-type
-- supertags by primary key, changing only their version. Only migrations write these
-- nodes. No existing row is refused or needs a data rewrite.
select 0
