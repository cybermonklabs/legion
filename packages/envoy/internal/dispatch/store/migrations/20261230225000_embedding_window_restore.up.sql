-- Replaces embedding_windows_enqueue, which writes the windows of one owner, so that a text that
-- returns gets its current text, hash and block IDs back in the vector's row. A call that is open
-- during a later replacement of the compatibility probe ends in the body that it began with, so
-- every process must write through this body before that replacement deploys.
--
-- A window's id names its first block alone, so its other blocks can change under the same text.
-- While legacy rows are authoritative, block-state reads and activation reconciliation take
-- covers from them.
-- The vector rows are written by a statement of their own ahead of the
-- queue's delete: the mark triggers of each table read the other as the statement leaves it, so
-- one statement for both would count the change twice.
--
-- It runs as its owner, as 20261230112931_search_upkeep_function_owners has it: create or replace
-- gives a function its caller's rights again where the new text does not say so.
create or replace function public.embedding_windows_enqueue(p_kind text, p_owner text, p_windows jsonb) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set enable_seqscan = off as $$
declare
  v_windows jsonb;
  v_project text;
  v_kept boolean;
  v_queued boolean := false;
begin
  lock table public.issues in access share mode;
  perform public.search_upkeep_touch_slots(array[public.search_upkeep_slot(p_kind, p_owner)]);
  select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object(
           'id', p_owner || '#' || w.suffix, 'text', w.text, 'covers', w.covers,
           'hash', pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(w.text, 'UTF8')), 'hex')))
  into v_windows
  from pg_catalog.jsonb_to_recordset(p_windows) as w (suffix text, text text, covers text[]);
  if v_windows is null then
    return;
  end if;
  v_project := public.embeddings_owner_project_key(p_kind, p_owner);

  v_kept := public.search_upkeep_kept_triggers_stand();
  if v_kept then
    insert into public.embeddings (kind, id, text_snapshot, content_hash, covers, project_key)
    select p_kind, w.id, w.text, w.hash, w.covers, v_project
    from pg_catalog.jsonb_to_recordset(v_windows) as w (id text, text text, hash text, covers text[])
    order by w.id
    on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        covers = excluded.covers,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = pg_catalog.now(),
        dead = false,
        dead_model = null,
        pending_since = pg_catalog.now()
    where embeddings.content_hash is distinct from excluded.content_hash;
    v_queued := found;
  end if;

  update public.embeddings e
  set text_snapshot = w.text,
      content_hash = w.hash,
      covers = w.covers,
      project_key = v_project,
      pending_since = case when e.content_hash = w.hash then e.pending_since else pg_catalog.now() end
  from pg_catalog.jsonb_to_recordset(v_windows) as w (id text, text text, hash text, covers text[])
  where e.kind = p_kind and e.id = w.id
    and ((v_kept and e.content_hash = w.hash) or (e.embedding is not null and e.embedded_hash = w.hash))
    and (e.text_snapshot, e.content_hash, e.covers) is distinct from (w.text, w.hash, w.covers);
  update public.embedding_queue q
  set covers = w.covers
  from pg_catalog.jsonb_to_recordset(v_windows) as w (id text, text text, hash text, covers text[])
  where q.kind = p_kind and q.id = w.id and q.content_hash = w.hash and q.covers is distinct from w.covers;

  with windows as materialized (
    select w.id, w.text, w.hash, w.covers,
           exists (select from public.embeddings e where e.kind = p_kind and e.id = w.id
                   and e.embedding is not null and e.embedded_hash = w.hash) as stored
    from pg_catalog.jsonb_to_recordset(v_windows) as w (id text, text text, hash text, covers text[])
  ), satisfied as (
    delete from public.embedding_queue q using windows w
    where w.stored and q.kind = p_kind and q.id = w.id
  ), queued as (
    insert into public.embedding_queue as q (kind, id, text_snapshot, content_hash, covers, project_key)
    select p_kind, w.id, w.text, w.hash, w.covers, v_project
    from windows w where not w.stored
    order by w.id
    on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        covers = excluded.covers,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = pg_catalog.now(),
        dead = false,
        dead_model = null,
        pending_since = pg_catalog.now()
    where q.content_hash is distinct from excluded.content_hash
    returning 1
  )
  select v_queued or exists (select from queued) into v_queued;
  if v_queued then
    perform pg_catalog.pg_notify('dispatch_embeddings', '');
  end if;
end $$;
