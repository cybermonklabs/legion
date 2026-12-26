-- Cache keys come from source text already admitted by its own policy. The cache mixes projects,
-- so only this exact hash/mode read runs as owner; direct request reads remain closed.
create function public.dispatch_read_display_trees(tree_version integer, sums bytea[], modes smallint[])
returns table (sum bytea, mode smallint, tree bytea)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select candidate.sum, candidate.mode, candidate.tree
  from (
    select stored.sum, stored.mode, stored.tree
    from public.text_trees stored
    where stored.version = $1 and stored.mode = any($3) and stored.sum = any($2)
    offset 0
  ) candidate
  where exists (
    select 1
    from unnest($2, $3) as requested (sum, mode)
    where requested.sum = candidate.sum and requested.mode = candidate.mode
  )
$$;
revoke all on function public.dispatch_read_display_trees(integer, bytea[], smallint[]) from public;
revoke all on function public.dispatch_read_display_trees(integer, bytea[], smallint[]) from dispatch_row_limited;
grant execute on function public.dispatch_read_display_trees(integer, bytea[], smallint[]) to dispatch_app;
