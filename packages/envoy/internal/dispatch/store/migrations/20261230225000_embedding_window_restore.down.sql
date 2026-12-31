-- Run by hand only before the permanent switch, after rolling back migrations that follow this
-- one. The normal reverse removes search_upkeep_switched first, so its absence is allowed here.
-- The state lock lets an open activation commit before the record is read and prevents a later
-- activation from passing that read before the original writer is restored.
begin;
set local lock_timeout = '500ms';
lock table public.search_upkeep_state in share row exclusive mode;

do $$
begin
  if pg_catalog.to_regclass('public.search_upkeep_switched') is not null then
    if exists (select from public.search_upkeep_switched) then
      raise exception using errcode = 'object_not_in_prerequisite_state',
        message = 'search upkeep has been activated on this database, so its old shape is stale; keep this schema and roll back the image alone';
    end if;
  end if;
end
$$;

create or replace function public.embedding_windows_enqueue(p_kind text, p_owner text, p_windows jsonb) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_windows jsonb;
  v_project text;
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
  -- A window's project is its owner's (embeddings_owner_project_key reads the id's owner part).
  v_project := public.embeddings_owner_project_key(p_kind, p_owner);

  if public.search_upkeep_kept_triggers_stand() then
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

delete from public.schema_migrations where version = 20261230225000;
commit;
