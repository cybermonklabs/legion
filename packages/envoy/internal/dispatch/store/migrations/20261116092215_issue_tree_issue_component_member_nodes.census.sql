-- 20261116092215 creates issue_component_member_nodes, a new table that holds no row at this
-- schema, and nothing else: it writes no row, rewrites none, and its foreign key to
-- issue_component_members adds no constraint a stored issue_component_members row could fail. It
-- cannot name the table, which does not exist when the census is taken. The number of existing
-- rows this migration would refuse or rewrite is therefore 0.
select 0
