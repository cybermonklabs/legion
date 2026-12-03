-- 20261116092214 creates component_nodes, a new table that holds no row at this schema, and
-- nothing else: it writes no row, rewrites none, and its foreign key to components adds no
-- constraint a stored components row could fail. It cannot name the table, which does not exist
-- when the census is taken. The number of existing rows this migration would refuse or rewrite is
-- therefore 0.
select 0
