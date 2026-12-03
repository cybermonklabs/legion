-- The migration creates three functions and a trigger on each of issue_trees, artifacts and
-- artifact_versions, which take a lock and write the catalog: it writes no row, rewrites none, and
-- a trigger runs only on later writes, never on the rows already there. The rows its rules hold are
-- an issue_trees row and the artifact and the versions it names, and issue_trees is a table only a
-- pending migration creates (20261117045607_issue_tree_rooms), which the census names nowhere, so
-- it counts nothing. The number of existing rows this migration would refuse or rewrite is
-- therefore 0.
select 0
