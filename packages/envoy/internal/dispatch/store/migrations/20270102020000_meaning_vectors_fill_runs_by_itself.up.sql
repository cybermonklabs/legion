-- 20270102020000_meaning_vectors_fill_runs_by_itself.up.sql: every fill of meaning_vectors that is not done runs to its end by itself.
--
-- A search of the present finds items by meaning in meaning_vectors alone, and answers by its words alone until the fill
-- is done. So a fill that waits for somebody would leave a database without its search by meaning. The migration that made
-- the table paused the fill of each database that held vectors until somebody recorded a backup, and a later one paused it
-- again and set a stop before the comments. Here the record of a backup, its rule and that stop go, and each fill that is
-- not done is no longer paused, one that somebody paused by hand too. A fill that is done keeps its row, its pause too.
--
-- The fill writes a copy of each vector, so the database grows while it runs. It reads and writes 200 vectors a batch and
-- keeps to DISPATCH_MEANING_FILL_DUTY and DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND. To stop it, set paused.
--
-- The lock on meaning_vectors_fill comes first. A batch locks the fill's row and then writes vectors, so this waits for an
-- open batch and keeps the next one off. A save takes no lock on the table. Its one row makes each change below short.
--
-- A server of the release before calls meaning_vectors_fill_batch by its name and reads done, paused and written alone. A
-- batch of it that waits for the lock here reads the row as this file leaves it, and where it stands at the end of a kind it
-- can fail once on the column that is gone; it has written nothing then.
--
-- Rollback: 20270102020000_meaning_vectors_fill_runs_by_itself.down.sql.
set local lock_timeout = '500ms';
lock table public.meaning_vectors_fill in access exclusive mode;

create or replace function public.meaning_vectors_fill_batch(p_limit integer)
returns table (written bigint, done boolean, paused boolean)
language plpgsql as $$
declare
  p public.meaning_vectors_fill%rowtype;
  v_kinds text[];
  v_ids text[];
  v_valid_kinds text[];
  v_valid_ids text[];
  v_refused bigint;
  v_next_kind text;
  v_written bigint;
  v_order constant text[] := public.meaning_vectors_fill_order();
begin
  if p_limit <= 0 then raise exception 'meaning vector fill batch size must be positive'; end if;
  select * into strict p from public.meaning_vectors_fill where singleton for update;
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
  -- Try each owner's key exclusively, without waiting. Writers hold it shared, so a busy owner
  -- ends the batch at once; a writer arriving later waits until the copy commits and then syncs.
  -- Unlike a source row lock, this does not clear the source page's all-frozen bit.
  if v_valid_kinds is not null then
    select count(*) filter (where not l.held) into v_refused from (
      select pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || o.kind || '/' || o.owner, 0)) as held
        from (select distinct k.kind, split_part(k.id, '#', 1) as owner
                from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)) o
    ) l;
    if v_refused <> 0 then
      raise exception 'meaning vector fill span has a key a writer holds' using errcode = '55P03';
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

alter table public.meaning_vectors_fill
  -- squawk-ignore ban-drop-constraint
  drop constraint meaning_vectors_fill_check,
  -- squawk-ignore ban-drop-constraint
  drop constraint meaning_vectors_fill_backup_ref_check,
  -- squawk-ignore ban-drop-column
  drop column requires_backup,
  -- squawk-ignore ban-drop-column
  drop column backup_ref,
  -- squawk-ignore ban-drop-column
  drop column pause_before;

update public.meaning_vectors_fill set paused = false where not done and paused;
