-- 20270102020000_meaning_vectors_fill_runs_by_itself.down.sql
--
-- The columns come back empty: no backup is asked for and no stop is set. A fill that is not done goes on.
set local lock_timeout = '500ms';
lock table public.meaning_vectors_fill in access exclusive mode;

alter table public.meaning_vectors_fill
  add column requires_backup boolean not null default false,
  add column backup_ref text constraint meaning_vectors_fill_backup_ref_check check (backup_ref ~ '[^[:space:]]'),
  add column pause_before text,
  add constraint meaning_vectors_fill_check check (not requires_backup or paused or backup_ref is not null);
alter table public.meaning_vectors_fill alter column requires_backup drop default;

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
  v_pause boolean;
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
      v_pause := p.pause_before is not distinct from v_next_kind;
      update public.meaning_vectors_fill
         set kind = v_next_kind, id = '', paused = v_pause, pause_before = nullif(p.pause_before, v_next_kind)
       where singleton;
      return query select 0::bigint, false, v_pause;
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

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (requires_backup, backup_ref, pause_before) on public.meaning_vectors_fill to dispatch_reader;
  end if;
end
$$;
