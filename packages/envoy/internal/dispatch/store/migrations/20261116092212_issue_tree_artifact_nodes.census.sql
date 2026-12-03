-- 20261116092212 creates artifact_nodes, a new table that holds no row at this schema, and nothing
-- else: it writes no row, rewrites none, and its foreign key to artifacts adds no constraint a
-- stored artifacts row could fail. It cannot name the table, which does not exist when the census
-- is taken. The number of existing rows this migration would refuse or rewrite is therefore 0.
select 0
