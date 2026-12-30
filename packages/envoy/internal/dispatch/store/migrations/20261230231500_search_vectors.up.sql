-- 20261230231500_search_vectors.up.sql
--
-- search_vectors is a rounded copy of the embeddings that a search by meaning at a past time compares: each issue, part of an
-- ask and block of a message that has a vector, a model and a time. PostgreSQL keeps a vector of embeddings outside its row,
-- and reading it there is most of the comparison's work. Here it lies in the row, at length 1 and in half precision, so two
-- rows fit in a page.
--
-- A distance from the copy is not the exact one. The search takes the nearest texts from the copy with a margin wider than the
-- largest difference (searchVectorsMargin), and orders them by the vectors of embeddings. The margin holds for vectors whose
-- length is between 0.001 and 1000. A row of the copy has no vector where that of embeddings is shorter or longer. While one
-- such row stands, a search of its kind compares embeddings itself, and so does a search whose own vector is one. A vector of
-- length 0 has no row: it is at no distance from any other, and a search leaves its text out.
--
-- The copy follows embeddings through triggers that the server installs once it serves (store.StartSearchVectorsFill), because
-- CREATE TRIGGER can wait behind a vacuum for longer than a migration may. A fill then copies the rows that were there before.
-- Until it ends, and whenever search_vectors_ready() is false, a search compares embeddings itself.
create table public.search_vectors (
  kind text not null check (kind in ('issue', 'ask_part', 'message_block')),
  id text not null,
  model text not null,
  embedded_at timestamptz not null,
  project_key text,
  covers text[],
  embedding public.halfvec(1536),
  primary key (kind, id)
) with (toast_tuple_target = 8160);
-- A row is longer than the size at which PostgreSQL moves values out of it. The target above and
-- PLAIN keep all of it in the row.
alter table public.search_vectors alter column embedding set storage plain;
create index search_vectors_project on public.search_vectors (kind, project_key);
create index search_vectors_unrounded on public.search_vectors (kind) where embedding is null;

-- The fill's place, and whether the copy was whole when it ended. triggers names the triggers that
-- the fill ran under (search_vectors_triggers): where it is null, the fill compares every row again.
-- To switch the copy off, set ready false, triggers null and paused true. To use it again, set paused
-- false.
create table public.search_vectors_fill (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  triggers text,
  ready boolean not null default false,
  paused boolean not null default false,
  check (not (ready and paused))
);
insert into public.search_vectors_fill default values;

-- search_vectors_rounded is the vector that the copy keeps of one of embeddings, or null where the margin does not hold for it.
create function public.search_vectors_rounded(p_embedding public.vector) returns public.halfvec
language sql immutable parallel safe as $$
  select case when public.vector_norm(p_embedding) between 0.001 and 1000
              then public.l2_normalize(p_embedding)::public.halfvec(1536) end
$$;

-- search_vectors_sync makes the copy of one row what embeddings now holds. A writer of embeddings
-- holds its owner's key in shared mode to its end, and a batch of the fill takes it alone, so a
-- batch never copies a row that a writer has changed and not committed: the batch gives up, or the
-- writer waits here and then corrects what the batch wrote. That needs a statement that sees the
-- batch's commit, so a copy is removed at READ COMMITTED alone.
create function public.search_vectors_sync(p_kind text, p_id text) returns void
language plpgsql as $$
begin
  perform pg_advisory_xact_lock_shared(hashtextextended('search_vectors:' || p_kind || '/' || split_part(p_id, '#', 1), 0));
  insert into public.search_vectors as v (kind, id, model, embedded_at, project_key, covers, embedding)
  select e.kind, e.id, e.model, e.embedded_at, e.project_key, e.covers, public.search_vectors_rounded(e.embedding)
    from public.embeddings e
   where e.kind = p_kind and e.id = p_id
     and e.embedding is not null and e.model is not null and e.embedded_at is not null
     and public.vector_norm(e.embedding) > 0
  on conflict (kind, id) do update
     set model = excluded.model, embedded_at = excluded.embedded_at, project_key = excluded.project_key,
         covers = excluded.covers, embedding = excluded.embedding;
  if found then
    return;
  end if;
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'removing a search vector requires read committed isolation' using errcode = '25001';
  end if;
  delete from public.search_vectors v where v.kind = p_kind and v.id = p_id;
end;
$$;

create function public.search_vectors_follow() returns trigger
language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    truncate public.search_vectors;
    return null;
  end if;
  if tg_op <> 'INSERT' and old.kind in ('issue', 'ask_part', 'message_block')
     and (tg_op = 'DELETE' or (old.kind, old.id) is distinct from (new.kind, new.id)) then
    perform public.search_vectors_sync(old.kind, old.id);
  end if;
  if tg_op <> 'DELETE' and new.kind in ('issue', 'ask_part', 'message_block') then
    perform public.search_vectors_sync(new.kind, new.id);
  end if;
  return null;
end;
$$;

-- search_vectors_fill_batch makes the next p_limit rows of the copy equal, in the order of kind and
-- id: it copies what is missing or differs, and removes what embeddings no longer has. It waits for
-- no writer: where one holds an owner's key, it raises lock_not_available and changes nothing.
create function public.search_vectors_fill_batch(p_limit integer) returns table (written bigint, done boolean)
language plpgsql as $$
declare
  f public.search_vectors_fill%rowtype;
  v_kinds constant text[] := array['ask_part', 'issue', 'message_block'];
  v_ids text[];
  v_refused bigint;
  v_written bigint;
  v_removed bigint;
begin
  select * into strict f from public.search_vectors_fill where singleton for update;
  if f.ready or f.paused then
    return query select 0::bigint, f.ready;
    return;
  end if;
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'the fill of the search vectors requires read committed isolation' using errcode = '25001';
  end if;
  if f.kind = '' then f.kind := v_kinds[1]; end if;
  select array_agg(k.id order by k.id) into v_ids
    from (
      (select e.id from public.embeddings e where e.kind = f.kind and e.id > f.id order by e.id limit p_limit)
      union
      (select v.id from public.search_vectors v where v.kind = f.kind and v.id > f.id order by v.id limit p_limit)
      order by id limit p_limit
    ) k;
  if v_ids is null then
    f.kind := v_kinds[array_position(v_kinds, f.kind) + 1];
    update public.search_vectors_fill set kind = coalesce(f.kind, ''), id = '', ready = f.kind is null where singleton;
    return query select 0::bigint, f.kind is null;
    return;
  end if;
  select count(*) filter (where not held) into v_refused
    from (
      select pg_try_advisory_xact_lock(hashtextextended('search_vectors:' || f.kind || '/' || o.owner, 0)) as held
        from (select distinct split_part(k.id, '#', 1) as owner from unnest(v_ids) as k(id) order by 1) o
    ) l;
  if v_refused <> 0 then
    raise exception 'a writer holds the key of a search vector of this batch' using errcode = '55P03';
  end if;
  insert into public.search_vectors as v (kind, id, model, embedded_at, project_key, covers, embedding)
  select e.kind, e.id, e.model, e.embedded_at, e.project_key, e.covers, public.search_vectors_rounded(e.embedding)
    from unnest(v_ids) as k(id) join public.embeddings e on e.kind = f.kind and e.id = k.id
   where e.embedding is not null and e.model is not null and e.embedded_at is not null
     and public.vector_norm(e.embedding) > 0
  on conflict (kind, id) do update
     set model = excluded.model, embedded_at = excluded.embedded_at, project_key = excluded.project_key,
         covers = excluded.covers, embedding = excluded.embedding
   where (v.model, v.embedded_at, v.project_key, v.covers, v.embedding) is distinct from
         (excluded.model, excluded.embedded_at, excluded.project_key, excluded.covers, excluded.embedding);
  get diagnostics v_written = row_count;
  delete from public.search_vectors v using unnest(v_ids) as k(id)
   where v.kind = f.kind and v.id = k.id
     and not exists (select from public.embeddings e
                      where e.kind = v.kind and e.id = v.id
                        and e.embedding is not null and e.model is not null and e.embedded_at is not null
     and public.vector_norm(e.embedding) > 0);
  get diagnostics v_removed = row_count;
  update public.search_vectors_fill set kind = f.kind, id = v_ids[cardinality(v_ids)] where singleton;
  return query select v_written + v_removed, false;
end;
$$;

-- search_vectors_triggers names what keeps the copy equal: the four triggers and the functions that
-- they and the fill run. It is null where a trigger is missing or does not fire in every session.
-- The xmin of a trigger changes whenever it is switched off or on, and that of a function whenever it
-- is replaced, so a load that went past the triggers, or another rule for the copy, gives another
-- name.
create function public.search_vectors_triggers() returns text
language sql stable as $$
  select case when count(*) = 4 then string_agg(t.oid::text || ':' || t.xmin::text, ' ' order by t.tgname) || ' ' || (
      select string_agg(p.oid::text || ':' || p.xmin::text, ' ' order by p.oid)
        from pg_catalog.pg_proc p
       where p.oid in ('public.search_vectors_follow()'::regprocedure, 'public.search_vectors_sync(text, text)'::regprocedure,
                       'public.search_vectors_fill_batch(integer)'::regprocedure, 'public.search_vectors_rounded(public.vector)'::regprocedure)) end
    from pg_catalog.pg_trigger t
   where t.tgrelid = 'public.embeddings'::regclass and t.tgenabled = 'A'
     and t.tgname in ('search_vectors_insert', 'search_vectors_update', 'search_vectors_delete', 'search_vectors_truncate')
$$;

create function public.search_vectors_ready() returns boolean
language sql stable as $$
  select coalesce((select f.ready and f.triggers = public.search_vectors_triggers()
                     from public.search_vectors_fill f where f.singleton), false)
$$;

-- search_vectors_hold is whether a search of one kind with this vector may read the copy: the copy is whole, and the margin
-- holds for the vector and for each text of that kind.
create function public.search_vectors_hold(p_kind text, p_query public.vector) returns boolean
language sql stable as $$
  select public.search_vectors_ready() and public.search_vectors_rounded(p_query) is not null
     and not exists (select from public.search_vectors v where v.kind = p_kind and v.embedding is null)
$$;

-- search_vectors_nearest_first answers the first p_first texts of one kind that were embedded by a time, of one project or,
-- where p_project is null, of all, the nearest to p_query first, and every text where p_first is null.
--
-- The comparison is a function so that PostgreSQL plans it by itself, with parallel workers. In the search's own statement it
-- asked for none.
create function public.search_vectors_nearest_first(p_kind text, p_model text, p_by timestamptz, p_project text, p_query public.vector, p_first integer)
  returns table (id text, covers text[], distance double precision)
  language plpgsql stable rows 4000
  set plan_cache_mode = force_custom_plan
  set max_parallel_workers_per_gather = 2
  set parallel_setup_cost = 10
  set parallel_tuple_cost = 0
  set min_parallel_index_scan_size = 0
  set work_mem = '32MB'
as $$
declare
  v_query constant public.halfvec(1536) := public.search_vectors_rounded(p_query);
begin
  return query
    select compared.id, compared.covers, 1 + compared.apart
      from (select x.id, x.covers, x.embedding <#> v_query as apart
              from public.search_vectors x
             where x.kind = p_kind and x.model = p_model and x.embedded_at <= p_by
               and (p_project is null or x.project_key = p_project)
             order by x.embedding <#> v_query, x.id
             limit p_first) compared;
end
$$;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (kind, id, model, embedded_at, project_key, covers, embedding) on public.search_vectors to dispatch_reader;
    grant select (singleton, kind, id, triggers, ready, paused) on public.search_vectors_fill to dispatch_reader;
  end if;
end $$;
