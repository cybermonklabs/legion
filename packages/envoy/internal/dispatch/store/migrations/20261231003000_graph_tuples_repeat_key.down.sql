-- graph_tuples_once and graph_tuples_value_once kept a repeated fact out of graph_tuples before
-- graph_tuples_repeat_key, and the store drops them once it stands. So this file drops it only while
-- both stand with their definitions and are valid. It refuses otherwise, since nothing else would
-- keep a repeated fact out.
-- Build the two again first:
--
--   create unique index concurrently graph_tuples_once
--     on public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, source_event, asserted)
--     where to_kind <> 'value' and source_event <> 0;
--   create unique index concurrently graph_tuples_value_once
--     on public.graph_tuples (from_kind, from_id, kind, md5(to_id), source_event, asserted)
--     where to_kind = 'value' and source_event <> 0;
--
-- A refused lock changes nothing: run the file again.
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
      where indrelid = 'public.graph_tuples'::regclass and indisvalid and pg_get_indexdef(indexrelid) in (
        'CREATE UNIQUE INDEX graph_tuples_once ON public.graph_tuples USING btree (from_kind, from_id, kind, to_kind, to_id, source_event, asserted) WHERE ((to_kind <> ''value''::text) AND (source_event <> 0))',
        'CREATE UNIQUE INDEX graph_tuples_value_once ON public.graph_tuples USING btree (from_kind, from_id, kind, md5(to_id), source_event, asserted) WHERE ((to_kind = ''value''::text) AND (source_event <> 0))')) < 2 then
    raise exception 'graph_tuples_repeat_key stays: graph_tuples_once and graph_tuples_value_once do not both stand as they were, unique and valid, so nothing else keeps a repeated fact out of graph_tuples'
      using hint = 'Build the two again with the statements at the head of this file, then run this file again.';
  end if;
  drop index if exists public.graph_tuples_repeat_key;
end
$$;
