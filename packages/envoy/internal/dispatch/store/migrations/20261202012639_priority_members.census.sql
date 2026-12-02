-- The stored parent's set can be inherited as a whole only when every chain fits within
-- refs.IssueDepthCap. Count each issue that reaches a 33rd parent, including cycles.
with recursive parents(parent_key, depth) as (
  select i.parent_key, 0 from public.issues i where i.parent_key is not null
  union all
  select p.parent_key, walk.depth + 1
  from parents walk join public.issues p on p.key = walk.parent_key
  where walk.depth < 33
)
select count(*) from parents where depth = 33;
