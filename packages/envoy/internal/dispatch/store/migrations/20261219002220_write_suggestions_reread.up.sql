-- 20261219002220_write_suggestions_reread.up.sql — one batch of the fill's one-time pass over
-- write_suggestions (store.keyPasses, write_suggestions_reread).
--
-- A write suggestion's project_key and target_project_key are what
-- dispatch_project_of_suggestion_source and dispatch_project_of_item (20261217062945) answered when
-- its key trigger fired. A change after that of the item it names, or of the document its source
-- is on, leaves it stale: a document's removal or rename, or a session's placement. This slice's
-- re-reads follow every such change from its release on, and write_suggestions' fill writes only
-- rows whose keys are both null, so a row that went stale between 2k's release and this one is
-- mended here, once (plan ledger H94).
--
-- dispatch_reread_write_suggestions(cursor_id, batch_size) takes the next batch_size rows past the
-- id cursor_id, in id order, and answers how many it wrote and the last id it took, null where it
-- took none, which is the pass done. It runs in three statements, each with a snapshot of its own
-- (a volatile function takes a new snapshot for each statement it runs):
--   1. it reads the batch's ids, each row's target and the document and ask its source is on;
--   2. it takes their locks, as a live write takes them (dispatch_share_item_targets,
--      20261218184331): the name lock of each item shared, then the session lock of each
--      conversation file an item resolves through. A write of one of those items, or a placement
--      of one of those sessions, that holds its lock commits before the pass reads on, and one that
--      comes later waits for the pass's batch, and its re-read sees what the pass wrote. Without
--      them the pass could read a target before such a write committed, find the row untouched by
--      the write's re-read (the row already held the write's answer), and write its older answer
--      over it;
--   3. it reads each row's stored keys and the keys the two functions answer now, and writes a row
--      only where they differ and where its stored keys are still the ones it read (a
--      compare-and-set): a writer that takes none of these locks, an issue's move
--      (20261217063010), can re-key the row while the pass runs; Postgres then checks the
--      update's condition again against the row the move wrote, which no longer holds the keys
--      the pass read, so the move's keys stay.
--
-- It runs as its owner (security definer, search_path pinned to pg_catalog, public, pg_temp), so
-- it reads and writes rows no policy shows the fill's login, and EXECUTE is revoked from PUBLIC and
-- granted to dispatch_app (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). Its update writes key
-- columns alone, which write_suggestions' key trigger (`update of source_issue_key,
-- source_artifact_id, source_ask_id, suggested_kind, suggested_id`) does not act on.
--
-- This makes a function and takes no table lock; nothing calls it until the fill's pass. Rollback
-- is an image rollback; the function stays.
create function public.dispatch_reread_write_suggestions(cursor_id uuid, batch_size integer,
  out written bigint, out last_id uuid)
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  ids uuid[];
  kinds text[];
  items text[];
begin
  select array_agg(b.id order by b.id) into ids
  from (
    select w.id from public.write_suggestions w
    where cursor_id is null or w.id > cursor_id
    order by w.id
    limit batch_size
  ) b;
  if ids is null then
    written := 0;
    last_id := null;
    return;
  end if;
  select array_agg(k.kind), array_agg(k.item) into kinds, items
  from public.write_suggestions w
  cross join lateral (values (w.suggested_kind, w.suggested_id), ('document', w.source_artifact_id::text),
    ('ask', w.source_ask_id::text)) as k(kind, item)
  where w.id = any(ids) and k.item is not null;
  perform public.dispatch_share_item_targets(coalesce(kinds, '{}'), coalesce(items, '{}'));
  with batch as materialized (
    select w.id, w.project_key as stored_project, w.target_project_key as stored_target,
      public.dispatch_project_of_suggestion_source(w.source_issue_key, w.source_artifact_id, w.source_ask_id) as project_key,
      public.dispatch_project_of_item(w.suggested_kind, w.suggested_id) as target_project_key
    from public.write_suggestions w
    where w.id = any(ids)
  ), reread as (
    update public.write_suggestions t set project_key = b.project_key, target_project_key = b.target_project_key
    from batch b
    where t.id = b.id
      and (b.project_key, b.target_project_key) is distinct from (b.stored_project, b.stored_target)
      and (t.project_key, t.target_project_key) is not distinct from (b.stored_project, b.stored_target)
    returning 1
  )
  select count(*) into written from reread;
  last_id := ids[cardinality(ids)];
end $$;
revoke execute on function public.dispatch_reread_write_suggestions(uuid, integer) from public;
grant execute on function public.dispatch_reread_write_suggestions(uuid, integer) to dispatch_app;
