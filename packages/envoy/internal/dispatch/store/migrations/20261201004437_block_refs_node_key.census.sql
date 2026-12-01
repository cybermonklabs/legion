-- The unique index refuses a write only where two rows that name a node share their node, kind
-- and far end, and the build fails where two such rows exist: count those groups, which must be
-- none.
select count(*) from (
  select 1 from block_refs
  where node_kind is not null
  group by node_kind, node_address, kind, to_kind, to_id
  having count(*) > 1
) duplicate;
