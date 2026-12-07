-- Run by hand, and only once no process of a build that fills these columns serves: every writer
-- of this release names the row's node on the issue or document row it inserts, so it fails on a
-- table without them. No runner applies a rollback script. Dropping a column drops the foreign key
-- and the partial index on null markers built over it (20261207024206, 20261207024207) with it;
-- run their rollback scripts first to drop those indexes concurrently. The object pass of a build
-- before this one finds every row owed a node by testing it for its node, as it did before the
-- columns existed.
alter table issues drop constraint if exists issues_node,
  drop column if exists node_kind, drop column if exists node_address;

alter table artifacts drop constraint if exists artifacts_node,
  drop column if exists node_kind, drop column if exists node_address;
