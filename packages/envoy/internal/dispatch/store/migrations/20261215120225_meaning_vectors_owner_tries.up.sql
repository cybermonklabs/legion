-- 20261215120225_meaning_vectors_owner_tries.up.sql - the owner repair, the fill and the spec
-- version trigger try a meaning vector owner's key and its rows rather than wait for them.
--
-- A meaning vector owner's key is hashtextextended('meaning_vectors:' || kind || '/' ||
-- split_part(id, '#', 1), 0), the key 20261212052520's sync and statement triggers take in shared
-- mode before they read a source (store.MeaningVectorOwnerKey). Every writer of a source that can
-- change a copy takes it there, so a transaction that holds the key exclusively sees no source of
-- that owner change under it: a writer's row change waits for the holder in its trigger, then
-- syncs again.
--
-- meaning_vectors_repair_owner held the owner's source rows FOR SHARE for its whole transaction,
-- which every writer of those rows (an issue title's upsert, a post delete's window delete, the
-- queue's owed write) waited for inside its own. It now tries the owner's key exclusively, as the
-- fill tries each owner of its batch, and raises 55P03 with the owner in its detail when a writer
-- or the fill holds it; the caller leaves a busy owner queued, as it left a locked source. It
-- reads the sources without a row lock, which also leaves their pages all-frozen.
--
-- meaning_vectors_fill_batch takes its progress row NOWAIT, so a batch that meets an operator's
-- update of the row yields with 55P03 rather than waiting for it, and its refusal of an owner's
-- key names the owner in the error's detail.
--
-- embeddings_enqueue_issue_spec is 20261211140312's, but for one try: the version's transaction
-- writes the issue's vectorless row only where it also takes the issue's owner key in shared mode
-- without waiting. A relabel of that row runs the sync, which takes the key, and the fill or an
-- owner repair may hold it exclusively; where one does, the version goes down the owed path, as it
-- does where a claim holds the row.
--
-- Each statement replaces one function body and runs none, so no table is locked or rewritten.
-- During a roll the release before this one calls these same bodies, with the same arguments and
-- the same errors: it reads 55P03 from the repair as a busy owner and from the fill as a yield, as
-- it did. A repair transaction of that release that took its rows FOR SHARE before this migration
-- committed holds them to its end; a writer of this release does not wait for them inside its
-- transaction (store.HoldStep.AwaitingRows, the queue's FOR UPDATE SKIP LOCKED). An image rollback
-- needs no schema rollback.
create or replace function public.meaning_vectors_repair_owner(p_kind text, p_owner text) returns void
language plpgsql as $$
declare
  v_owner text := case when p_kind in ('issue', 'document_block') then p_owner else split_part(p_owner, '/', 2) end;
  v_probe text := case when p_kind = 'issue' then p_owner else p_owner || '#' end;
  v_kinds text[];
  v_ids text[];
  v_metadata record;
begin
  if not pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || p_kind || '/' || p_owner, 0)) then
    raise exception 'meaning vector owner %/% is held by a writer or the fill', p_kind, p_owner
      using errcode = '55P03', detail = p_kind || '/' || p_owner;
  end if;
  select array_agg(s.kind order by s.kind, s.id), array_agg(s.id order by s.kind, s.id)
    into v_kinds, v_ids
    from (
      select e.kind, e.id from public.embeddings e
       where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
              or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
    ) s;
  select * into v_metadata from public.meaning_vectors_owner(p_kind, v_probe);
  if not found then
    delete from public.meaning_vectors where kind = p_kind and owner_id = v_owner;
    return;
  end if;
  delete from public.meaning_vectors v
   where v.kind = p_kind and v.owner_id = v_owner
     and (v.project_key is distinct from v_metadata.project_key or not exists (
       select 1 from public.embeddings e
        where e.kind = v.kind and e.id = v.id and e.embedding is not null and e.model is not null
     ));
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select v_metadata.project_key, e.kind, e.id, v_metadata.owner_id, v_metadata.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_kinds, v_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
         (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
end;
$$;

create or replace function public.meaning_vectors_fill_batch(p_limit integer)
returns table (written bigint, done boolean, paused boolean)
language plpgsql as $$
declare
  p public.meaning_vectors_fill%rowtype;
  v_kinds text[];
  v_ids text[];
  v_valid_kinds text[];
  v_valid_ids text[];
  v_refused text;
  v_next_kind text;
  v_written bigint;
  v_order constant text[] := array['ask_part', 'comment_block', 'document_block', 'issue', 'message_block'];
begin
  if p_limit <= 0 then raise exception 'meaning vector fill batch size must be positive'; end if;
  select * into strict p from public.meaning_vectors_fill where singleton for update nowait;
  if p.done or p.paused then
    return query select 0::bigint, p.done, p.paused;
    return;
  end if;
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'meaning vector fill requires read committed isolation' using errcode = '25001';
  end if;
  if p.kind = '' then p.kind := v_order[1]; end if;
  if array_position(v_order, p.kind) is null then
    raise exception 'unknown meaning vector fill kind %', p.kind;
  end if;
  select array_agg(b.kind order by b.kind, b.id), array_agg(b.id order by b.kind, b.id)
    into v_kinds, v_ids
    from (
      select e.kind, e.id from public.embeddings e
       where e.kind = p.kind and e.id > p.id
       order by e.id limit p_limit
    ) b;
  if v_kinds is null then
    v_next_kind := v_order[array_position(v_order, p.kind) + 1];
    if v_next_kind is null then
      update public.meaning_vectors_fill set done = true where singleton;
      return query select 0::bigint, true, false;
    else
      update public.meaning_vectors_fill set kind = v_next_kind, id = '' where singleton;
      return query select 0::bigint, false, false;
    end if;
    return;
  end if;
  select array_agg(e.kind order by e.kind, e.id), array_agg(e.id order by e.kind, e.id)
    into v_valid_kinds, v_valid_ids
    from unnest(v_kinds, v_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null;
  -- Each owner's key is tried until one is refused: the batch then ends, and a writer that came
  -- later waits for the copy to commit and then syncs.
  if v_valid_kinds is not null then
    select o.kind || '/' || o.owner into v_refused from (
      select distinct k.kind, split_part(k.id, '#', 1) as owner
        from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)
    ) o
     where not pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || o.kind || '/' || o.owner, 0))
     limit 1;
    if v_refused is not null then
      raise exception 'meaning vector fill span has a key a writer holds'
        using errcode = '55P03', detail = v_refused;
    end if;
  end if;
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select o.project_key, e.kind, e.id, o.owner_id, o.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
    cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
   where e.embedding is not null and e.model is not null
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
         (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
  get diagnostics v_written = row_count;
  update public.meaning_vectors_fill
     set kind = v_kinds[array_length(v_kinds, 1)], id = v_ids[array_length(v_ids, 1)]
   where singleton;
  return query select v_written, false, false;
end;
$$;

create or replace function embeddings_enqueue_issue_spec() returns trigger language plpgsql as $$
declare
  v_key text;
  v_title text;
begin
  select i.key, i.title into v_key, v_title
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary
  for no key update of i;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
  ) then
    perform 1 from embeddings e
    where e.kind = 'issue' and e.id = v_key and e.embedding is null
    for update skip locked;
    if found and pg_try_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || 'issue' || '/' || split_part(v_key, '#', 1), 0)) then
      perform embeddings_enqueue('issue', v_key, issue_embedding_text(v_title, issue_embedding_spec(v_key)));
    else
      insert into embeddings_issue_owed (issue_key, owed_at, next_attempt_at)
      values (v_key, now(), now())
      on conflict (issue_key) do update
        set owed_at = greatest(excluded.owed_at, embeddings_issue_owed.owed_at + interval '1 microsecond'),
            next_attempt_at = excluded.next_attempt_at;
      perform pg_notify('dispatch_embeddings', '');
    end if;
  end if;
  return new;
end;
$$;
