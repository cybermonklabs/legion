-- 20261209213003 creates embeddings_issue_owed, which holds no row at this schema, and an index on
-- it, and replaces two function bodies without running either: no existing row is read, refused
-- or rewritten. It cannot name the new table, which does not exist when the census is taken.
select 0;
