-- graph_tuples_once and graph_tuples_value_once kept a repeated fact out of graph_tuples before
-- graph_tuples_repeat_key, and the store drops them once it stands. So this file drops it only while
-- both stand and are valid. It refuses otherwise, since nothing else would keep a repeated fact out.
-- Build the two again first, with the statements of 20261109013400_graph_store.up.sql and
-- `concurrently`. A refused lock changes nothing: run the file again.
--
-- The migration's version stays recorded, so the index is owed again, and the background job of a
-- release that declares it builds it at its next round (store/background-index-builds.md).
do $$
begin
  perform set_config('lock_timeout', '500ms', true);
  lock table public.graph_tuples in access exclusive mode;
  if (select count(*) from pg_catalog.pg_index
      where indexrelid in (to_regclass('public.graph_tuples_once'), to_regclass('public.graph_tuples_value_once')) and indisvalid) < 2 then
    raise exception 'graph_tuples_repeat_key stays: graph_tuples_once and graph_tuples_value_once do not both stand and are valid, so nothing else keeps a repeated fact out of graph_tuples'
      using hint = 'Build the two again with the statements of 20261109013400_graph_store.up.sql and concurrently, then run this file again.';
  end if;
  drop index if exists public.graph_tuples_repeat_key;
end
$$;
