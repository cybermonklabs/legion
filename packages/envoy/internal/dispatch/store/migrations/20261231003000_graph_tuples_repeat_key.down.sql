-- graph_tuples_once and graph_tuples_value_once kept a repeated fact out of graph_tuples before
-- graph_tuples_repeat_key, and the store drops them once it stands. So this file drops it only while
-- both stand, are unique and are valid. It refuses otherwise, since nothing else would keep a
-- repeated fact out.
-- Build the two again first, with the statements of 20261109013400_graph_store.up.sql and
-- `concurrently`. A refused lock changes nothing: run the file again.
--
-- A server drops the two older ones under the key store.IndexRetirementLockKey. This file takes that
-- key first: a drop that waited behind this file's table lock would leave the table with no index
-- that keeps a repeated fact out.
--
-- The migration's version stays recorded, so the index is owed again, and the background job of a
-- release that declares it builds it at its next round (store/background-index-builds.md).
do $$
begin
  if not pg_try_advisory_xact_lock(5928237158392744280) then
    raise exception 'graph_tuples_repeat_key stays: a server is dropping retired indexes or building a search index'
      using hint = 'Run this file again once the server is done.';
  end if;
  perform set_config('lock_timeout', '500ms', true);
  lock table public.graph_tuples in access exclusive mode;
  if (select count(*) from pg_catalog.pg_index
      where indexrelid in (to_regclass('public.graph_tuples_once'), to_regclass('public.graph_tuples_value_once')) and indisunique and indisvalid) < 2 then
    raise exception 'graph_tuples_repeat_key stays: graph_tuples_once and graph_tuples_value_once are not both there, unique and valid, so nothing else keeps a repeated fact out of graph_tuples'
      using hint = 'Build the two again with the statements of 20261109013400_graph_store.up.sql and concurrently, then run this file again.';
  end if;
  drop index if exists public.graph_tuples_repeat_key;
end
$$;
