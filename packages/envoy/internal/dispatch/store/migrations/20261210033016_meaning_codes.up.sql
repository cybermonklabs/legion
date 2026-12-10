-- 20261210033016_meaning_codes.up.sql — each comment and document window's binary key and
-- half-precision vector, kept beside its vector, per vector set.
--
-- Why it exists. Meaning search ranks each kind of window by its cosine distance to the query, and
-- the comment and document arms read every stored vector of their kind to do it (about 1.2 M
-- comment and 3 M document windows in production), which a search cannot do inside its bound. A
-- later release ranks those windows by an exact Hamming scan over narrow rows instead: each row
-- holds the window's 1-bit-per-dimension key (binary_quantize of its vector) inline, with the
-- owner's facts a search filters on, and a rescore reads the half-precision vector of the few
-- thousand nearest keys. This migration makes the tables that hold them, the triggers that keep
-- them in step with every write of a window's vector, and the set registry the fill
-- (store/meaning_codes_fill.go) records its progress in. Nothing reads the tables yet.
--
-- A vector set. Each set of vectors search can read has its own tables, created and dropped by
-- meaning_codes_create_set and meaning_codes_drop_set below. The current set is the vectors of
-- embeddings, with the empty suffix: meaning_codes_comment, meaning_codes_document and
-- meaning_halfvecs. A set of another store (embedding_set_rows, whose rows carry no model column
-- and name their set by set_id) gets the suffix _s<id>, its set's identity as the model of every
-- row, and triggers that name that store's columns alone.
--
-- Why the current set is written out here rather than made by a call of meaning_codes_create_set.
-- The pre-deploy census refuses a migration that touches a table above pgmigrate.CensusTableLimit
-- unless every statement of it is catalog-only (pgmigrate/exempt.go), and embeddings is far above
-- the limit in production. A create trigger on embeddings is catalog-only, and a select that calls
-- a function is not; and a function's body is not read by the census at all, so the triggers it
-- would create on embeddings and artifacts would be locks the census neither counts nor checks
-- for holders (pgmigratetest.CheckTouchedTablesAgainstLocks). So every statement below is a
-- create table, a create index on a table this migration creates, a create function or a create
-- trigger, and the census exempts the migration whatever the size of embeddings and artifacts.
-- The current set's objects are word for word what meaning_codes_create_set('', null,
-- 'embeddings', null, 1536) makes (store's TestTheCurrentSetIsWhatTheSetFunctionMakes holds them
-- equal), and its registry row is 20261210033017's, which reads embeddings and writes that row
-- alone.
--
-- The registry, meaning_codes_sets. One row per set: its suffix, its set id (null for the current
-- set until vector sets exist), its store, its identity, its dimension, and the fill's progress
-- (phase, the kind and id of its cursor, the sweeps made). paused stops the fill at its next
-- batch. requires_backup is set on the current set where its source held window vectors when the
-- set was registered: the first fill of a deployment then starts paused, and the check refuses to
-- unpause it until backup_ref names a backup taken after the deploy
-- (`update meaning_codes_sets set backup_ref = '<backup id and time>', paused = false where suffix = ''`).
--
-- The owner's facts, meaning_code_owner. The owner of a document window is the doc artifact its
-- id begins with; of a comment window, the comment its "comment/<uuid>" begins with. The project is
-- embeddings_owner_project_key's rule (20261109120000): a document's own, and a comment's issue's,
-- else the project of the document it is on. A window whose owner is gone, or of no project (a
-- session's document), has no owner and no code. No route moves an item between projects or
-- issues, and no write changes an author, so the facts a row is written with stay true.
--
-- The triggers. On the current set's source, each once a statement, over the statement's
-- transition tables:
--
--   meaning_codes_a_insert   after insert: writes the inserted window rows with a vector
--   meaning_codes_b_update   after update: forgets the keys that left, writes the rows whose
--                            vector, model or embedded_at changed or that came under a new key,
--                            and moves changed covers alone, writing the whole row of a window
--                            that has none yet, so one whose covers change before the fill
--                            reaches it is coded at once
--   meaning_codes_d_delete   after delete: forgets the deleted window rows' keys
--   meaning_codes_e_truncate after truncate
--
-- meaning_codes_write(kinds, ids) writes a batch of keys in one statement: a code and a
-- half-precision row for each whose row holds a vector, a model, an embedded_at and an owner, each
-- upsert guarded by `is distinct from`, and the key forgotten otherwise; meaning_codes_forget(kinds,
-- ids) deletes a batch's codes and half-precision rows. Once a statement rather than once a row,
-- because the work for a batch is one statement's where a row trigger ran three for each row: in a
-- commit of 3,000 vectors through embedqueue's commitEmbeddings the row triggers' functions took
-- 1.06 to 1.31 s and these 0.51 to 0.59 s, measured side by side on one database (INFRA-8556's
-- review of c49b480eedf7). The rows old and new are matched by `except`, a hashed or sorted set
-- operation, never by a join: a transition table has no statistics, and a join of two read as one
-- row each was planned as a nested loop that took 5.8 s for 3,000 rows.
--
-- A vector changed is told from one kept without reading either: an update that does not set the
-- vector keeps its TOAST pointer, so pg_column_toast_chunk_id (PostgreSQL 17, which
-- 20261210033015 requires) answers the same chunk, and an update that sets it stores a new one; a
-- vector small enough to stay in the row (a set of few dimensions) is compared by value. So the
-- queue's claims and retries (next_attempt_at, attempt_count, dead) write no code, and a vector
-- written again is written again, a no-op under the `is distinct from` guards. A set of
-- embedding_set_rows reads only its own rows of each transition table (set_id), so a row moved
-- into it from another set under another key takes no code of the row at that key. Each trigger
-- runs inside the writing transaction, after the statement has locked its source rows, whichever
-- build wrote them.
--
-- meaning_owner_removed, after delete of a doc artifact, deletes that document's windows from the
-- sources of every set, so every build's removal of a document takes its codes with it: the
-- removal route clears no window row, and a window left behind would keep a code whose owner is
-- gone.
--
-- Sizes. Each code row is about 368 bytes, its key held inline (storage plain); each
-- half-precision row about 3.1 KB, its vector inline (plain) and its id and covers kept in the
-- row unless the row would not fit a page (main), so no rescore reads TOAST. The code tables
-- vacuum after 1 % of inserts and 2 % of changes, and analyze after 2 %.
--
-- What it locks. Each create trigger takes SHARE ROW EXCLUSIVE on its table until the commit: a
-- read waits for nothing, a write waits for the migration. The functions come first, then the
-- triggers, artifacts before embeddings, the order a document's removal takes them. The
-- lock_timeout below is shorter than deadlock_timeout, so against a writer that takes the two in
-- another order the migration gives up first, having applied nothing, and pgmigrate applies it
-- again (20261124011834's header says the same of its triggers).
--
-- Census: every statement is catalog-only, as above, so the census exempts the migration and its
-- census answers 0.
set local lock_timeout = '500ms';

create table public.meaning_codes_sets (
  suffix          text primary key check (suffix ~ '^(_s[1-9][0-9]*)?$'),
  set_id          bigint unique,
  store           text not null check (store in ('embeddings', 'embedding_set_rows')),
  identity        text check (identity <> ''),
  dimension       integer not null check (dimension between 1 and 2000),
  phase           text not null check (phase in ('fill', 'sweep', 'reconcile', 'done')),
  kind            text not null default 'comment_block' check (kind in ('comment_block', 'document_block')),
  id              text not null default '',
  sweeps          integer not null default 0 check (sweeps >= 0),
  paused          boolean not null,
  requires_backup boolean not null,
  backup_ref      text check (backup_ref ~ '[^[:space:]]'),
  check ((store = 'embeddings') = (identity is null)),
  check ((store = 'embeddings') = (suffix = '')),
  check (suffix = '' or suffix = '_s' || set_id),
  check (not requires_backup or paused or backup_ref is not null)
);

create function public.meaning_code_owner(p_kind text, p_id text)
returns table (owner_id uuid, issue_key text, project_key text, author_id text)
language sql stable as $$
  select a.id, a.issue_key, a.project_key, a.created_by ->> 'id'
    from public.artifacts a
   where p_kind = 'document_block'
     and a.id = case when split_part(p_id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                     then split_part(p_id, '#', 1)::uuid end
     and a.kind = 'doc'
     and a.project_key is not null
  union all
  select c.id, c.issue_key, coalesce(i.project_key, d.project_key), c.author ->> 'id'
    from public.comments c
    left join public.issues i on i.key = c.issue_key
    left join public.artifacts d on d.id = c.artifact_id
   where p_kind = 'comment_block'
     and split_part(split_part(p_id, '#', 1), '/', 1) = 'comment'
     and c.id = case when split_part(split_part(p_id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                     then split_part(split_part(p_id, '#', 1), '/', 2)::uuid end
     and coalesce(i.project_key, d.project_key) is not null
$$;

-- meaning_codes_create_set makes one set's tables, indexes, functions and triggers, and registers
-- it: p_suffix is '' for the current set and '_s' || p_set_id for a set of embedding_set_rows,
-- p_store is the set's store as vectorsets.Store writes it, p_identity is null for the embeddings
-- store, whose rows carry their model, and the set's identity otherwise, the model of every row.
-- The set starts done where its source holds no window vector of it, and at the fill otherwise;
-- the current set then starts paused until a backup is recorded.
create function public.meaning_codes_create_set(p_suffix text, p_set_id bigint, p_store text, p_identity text, p_dimension integer)
returns void
language plpgsql as $create$
declare
  v_comment text := 'meaning_codes_comment' || p_suffix;
  v_document text := 'meaning_codes_document' || p_suffix;
  v_halfvecs text := 'meaning_halfvecs' || p_suffix;
  v_prefix text := 'meaning_codes' || p_suffix;
  v_source text;
  v_model text;
  v_kept text;
  v_in_e text := '';
  v_in_n text := '';
  v_in_o text := '';
  v_model_n text := 'null::text';
  v_model_o text := 'null::text';
  v_table text;
  v_any boolean;
begin
  if p_suffix !~ '^(_s[1-9][0-9]*)?$' then
    raise exception 'meaning_codes_create_set: % is no set suffix (the current set''s is empty, another set''s is _s and its id)', pg_catalog.quote_literal(p_suffix);
  end if;
  if p_store = 'embeddings' then
    if p_suffix <> '' or p_identity is not null or p_dimension <> 1536 then
      raise exception 'meaning_codes_create_set: the embeddings store holds the current set alone, with the empty suffix, no identity and 1536 dimensions';
    end if;
    v_source := 'embeddings';
    v_model := 'e.model';
    v_kept := 'e.embedding is not null and e.model is not null and e.embedded_at is not null';
    v_model_n := 'n.model';
    v_model_o := 'o.model';
  elsif p_store = 'embedding_set_rows' then
    if p_set_id is null or p_suffix <> '_s' || p_set_id or p_identity is null or p_identity = '' then
      raise exception 'meaning_codes_create_set: a set of embedding_set_rows has an id, the suffix _s and that id, and an identity';
    end if;
    v_source := 'embedding_set_rows';
    v_model := pg_catalog.quote_literal(p_identity) || '::text';
    v_kept := 'e.embedding is not null and e.embedded_at is not null';
    v_in_e := pg_catalog.format('e.set_id = %s and ', p_set_id);
    v_in_n := pg_catalog.format('n.set_id = %s and ', p_set_id);
    v_in_o := pg_catalog.format('o.set_id = %s and ', p_set_id);
  else
    raise exception 'meaning_codes_create_set: % is no vector store (embeddings or embedding_set_rows)', pg_catalog.quote_literal(p_store);
  end if;
  if p_dimension is null or p_dimension not between 1 and 2000 then
    raise exception 'meaning_codes_create_set: a set''s dimension is between 1 and 2000, not %', p_dimension;
  end if;

  foreach v_table in array array[v_comment, v_document] loop
    execute pg_catalog.format($f$create table public.%I (
  id text primary key,
  owner_id uuid not null,
  issue_key text,
  project_key text not null,
  author_id text,
  model text not null,
  embedded_at timestamptz not null,
  bits bit(%s) storage plain not null
) with (autovacuum_vacuum_insert_scale_factor = 0.01, autovacuum_vacuum_scale_factor = 0.02,
        autovacuum_analyze_scale_factor = 0.02)$f$, v_table, p_dimension);
    execute pg_catalog.format('create index %I on public.%I (project_key, model, author_id)', v_table || '_project', v_table);
    execute pg_catalog.format('create index %I on public.%I (author_id, model)', v_table || '_author', v_table);
    execute pg_catalog.format('create index %I on public.%I (issue_key, model) where issue_key is not null', v_table || '_issue', v_table);
    execute pg_catalog.format('create index %I on public.%I (owner_id, model)', v_table || '_owner', v_table);
    execute pg_catalog.format('create index %I on public.%I (model, embedded_at)', v_table || '_embedded', v_table);
  end loop;
  execute pg_catalog.format($f$create table public.%I (
  kind text not null check (kind in ('comment_block', 'document_block')),
  id text storage main not null,
  embedding public.halfvec(%s) storage plain not null,
  covers text[] storage main,
  primary key (kind, id)
)$f$, v_halfvecs, p_dimension);

  execute pg_catalog.format($f$create function public.%I(p_kinds text[], p_ids text[]) returns void
language sql as $body$
  with keys as (select distinct k.kind, k.id from unnest(p_kinds, p_ids) as k (kind, id)),
  comments as (delete from public.%I c using keys k where k.kind = 'comment_block' and c.id = k.id),
  documents as (delete from public.%I c using keys k where k.kind = 'document_block' and c.id = k.id)
  delete from public.%I h using keys k where h.kind = k.kind and h.id = k.id;
$body$$f$, v_prefix || '_forget', v_comment, v_document, v_halfvecs);

  execute pg_catalog.format($f$create function public.%I(p_kinds text[], p_ids text[]) returns void
language sql as $body$
  with keys as (
    select distinct k.kind, k.id from unnest(p_kinds, p_ids) as k (kind, id)
     where k.kind in ('comment_block', 'document_block')
  ), owned as materialized (
    select e.kind, e.id, %s as model, e.embedded_at, e.covers, e.embedding,
           o.owner_id, o.issue_key, o.project_key, o.author_id
      from keys k
      join public.%I e on %se.kind = k.kind and e.id = k.id
      cross join lateral public.meaning_code_owner(e.kind, e.id) o
     where %s
  ), unowned as materialized (
    select k.kind, k.id from keys k where not exists (select 1 from owned w where w.kind = k.kind and w.id = k.id)
  ), forget_comments as (
    delete from public.%I c using unowned u where u.kind = 'comment_block' and c.id = u.id
  ), forget_documents as (
    delete from public.%I c using unowned u where u.kind = 'document_block' and c.id = u.id
  ), forget_halves as (
    delete from public.%I h using unowned u where h.kind = u.kind and h.id = u.id
  ), code_comments as (
    insert into public.%I as c (id, owner_id, issue_key, project_key, author_id, model, embedded_at, bits)
    select id, owner_id, issue_key, project_key, author_id, model, embedded_at, public.binary_quantize(embedding)::bit(%s)
      from owned where kind = 'comment_block'
    on conflict (id) do update
      set owner_id = excluded.owner_id, issue_key = excluded.issue_key, project_key = excluded.project_key,
          author_id = excluded.author_id, model = excluded.model, embedded_at = excluded.embedded_at, bits = excluded.bits
      where (c.owner_id, c.issue_key, c.project_key, c.author_id, c.model, c.embedded_at, c.bits)
            is distinct from (excluded.owner_id, excluded.issue_key, excluded.project_key, excluded.author_id,
                              excluded.model, excluded.embedded_at, excluded.bits)
  ), code_documents as (
    insert into public.%I as c (id, owner_id, issue_key, project_key, author_id, model, embedded_at, bits)
    select id, owner_id, issue_key, project_key, author_id, model, embedded_at, public.binary_quantize(embedding)::bit(%s)
      from owned where kind = 'document_block'
    on conflict (id) do update
      set owner_id = excluded.owner_id, issue_key = excluded.issue_key, project_key = excluded.project_key,
          author_id = excluded.author_id, model = excluded.model, embedded_at = excluded.embedded_at, bits = excluded.bits
      where (c.owner_id, c.issue_key, c.project_key, c.author_id, c.model, c.embedded_at, c.bits)
            is distinct from (excluded.owner_id, excluded.issue_key, excluded.project_key, excluded.author_id,
                              excluded.model, excluded.embedded_at, excluded.bits)
  )
  insert into public.%I as h (kind, id, embedding, covers)
  select kind, id, embedding::public.halfvec(%s), covers from owned
  on conflict (kind, id) do update
    set embedding = excluded.embedding, covers = excluded.covers
    where (h.embedding, h.covers) is distinct from (excluded.embedding, excluded.covers);
$body$$f$, v_prefix || '_write', v_model, v_source, v_in_e, v_kept, v_comment, v_document, v_halfvecs,
     v_comment, p_dimension, v_document, p_dimension, v_halfvecs, p_dimension);

  execute pg_catalog.format($f$create function public.%I() returns trigger
language plpgsql as $body$
declare
  v_kinds text[];
  v_ids text[];
begin
  select array_agg(n.kind), array_agg(n.id) into v_kinds, v_ids
    from new_rows n
   where %sn.kind in ('comment_block', 'document_block') and n.embedding is not null;
  if v_kinds is not null then
    perform public.%I(v_kinds, v_ids);
  end if;
  return null;
end;
$body$$f$, v_prefix || '_inserted', v_in_n, v_prefix || '_write');

  execute pg_catalog.format($f$create function public.%I() returns trigger
language plpgsql as $body$
declare
  v_kinds text[];
  v_ids text[];
begin
  select array_agg(g.kind), array_agg(g.id) into v_kinds, v_ids
    from (select o.kind, o.id from old_rows o where %so.kind in ('comment_block', 'document_block')
          except
          select n.kind, n.id from new_rows n where %sn.kind in ('comment_block', 'document_block')) g;
  if v_kinds is not null then
    perform public.%I(v_kinds, v_ids);
  end if;
  select array_agg(c.kind), array_agg(c.id) into v_kinds, v_ids
    from (select n.kind, n.id, %s, n.embedded_at, pg_catalog.pg_column_toast_chunk_id(n.embedding),
                 case when pg_catalog.pg_column_toast_chunk_id(n.embedding) is null then n.embedding::text end
            from new_rows n where %sn.kind in ('comment_block', 'document_block')
          except
          select o.kind, o.id, %s, o.embedded_at, pg_catalog.pg_column_toast_chunk_id(o.embedding),
                 case when pg_catalog.pg_column_toast_chunk_id(o.embedding) is null then o.embedding::text end
            from old_rows o where %so.kind in ('comment_block', 'document_block')) c;
  if v_kinds is not null then
    perform public.%I(v_kinds, v_ids);
  end if;
  update public.%I h set covers = c.covers
    from (select n.kind, n.id, n.covers from new_rows n
           where %sn.kind in ('comment_block', 'document_block') and n.embedding is not null
          except
          select o.kind, o.id, o.covers from old_rows o where %so.kind in ('comment_block', 'document_block')) c
   where h.kind = c.kind and h.id = c.id and h.covers is distinct from c.covers;
  select array_agg(c.kind), array_agg(c.id) into v_kinds, v_ids
    from (select n.kind, n.id, n.covers from new_rows n
           where %sn.kind in ('comment_block', 'document_block') and n.embedding is not null
          except
          select o.kind, o.id, o.covers from old_rows o where %so.kind in ('comment_block', 'document_block')) c
   where not exists (select 1 from public.%I h where h.kind = c.kind and h.id = c.id);
  if v_kinds is not null then
    perform public.%I(v_kinds, v_ids);
  end if;
  return null;
end;
$body$$f$, v_prefix || '_updated', v_in_o, v_in_n, v_prefix || '_forget', v_model_n, v_in_n, v_model_o, v_in_o,
     v_prefix || '_write', v_halfvecs, v_in_n, v_in_o, v_in_n, v_in_o, v_halfvecs, v_prefix || '_write');

  execute pg_catalog.format($f$create function public.%I() returns trigger
language plpgsql as $body$
declare
  v_kinds text[];
  v_ids text[];
begin
  select array_agg(o.kind), array_agg(o.id) into v_kinds, v_ids
    from old_rows o
   where %so.kind in ('comment_block', 'document_block');
  if v_kinds is not null then
    perform public.%I(v_kinds, v_ids);
  end if;
  return null;
end;
$body$$f$, v_prefix || '_deleted', v_in_o, v_prefix || '_forget');

  execute pg_catalog.format($f$create function public.%I() returns trigger
language plpgsql as $body$
begin
  truncate public.%I, public.%I, public.%I;
  return null;
end;
$body$$f$, v_prefix || '_truncated', v_comment, v_document, v_halfvecs);

  execute pg_catalog.format($f$create trigger %I after insert on public.%I
  referencing new table as new_rows for each statement execute function public.%I()$f$,
    v_prefix || '_a_insert', p_store, v_prefix || '_inserted');
  execute pg_catalog.format($f$create trigger %I after update on public.%I
  referencing old table as old_rows new table as new_rows for each statement execute function public.%I()$f$,
    v_prefix || '_b_update', p_store, v_prefix || '_updated');
  execute pg_catalog.format($f$create trigger %I after delete on public.%I
  referencing old table as old_rows for each statement execute function public.%I()$f$,
    v_prefix || '_d_delete', p_store, v_prefix || '_deleted');
  execute pg_catalog.format($f$create trigger %I after truncate on public.%I
  for each statement execute function public.%I()$f$, v_prefix || '_e_truncate', p_store, v_prefix || '_truncated');

  execute pg_catalog.format('select exists (select 1 from public.%I e where %se.kind in (''comment_block'', ''document_block'') and e.embedding is not null)',
    p_store, v_in_e) into v_any;
  insert into public.meaning_codes_sets (suffix, set_id, store, identity, dimension, phase, paused, requires_backup)
  values (p_suffix, p_set_id, p_store, p_identity, p_dimension, case when v_any then 'fill' else 'done' end,
          p_store = 'embeddings' and v_any, p_store = 'embeddings' and v_any);
end;
$create$;

-- meaning_codes_drop_set retires one set: the triggers on its source first, so no later write of
-- the source fires a function it drops, then its functions, its three tables (which frees their
-- storage) and its registry row. A store retiring a set calls it before it deletes the set's rows,
-- so those deletes fire no code trigger.
create function public.meaning_codes_drop_set(p_suffix text) returns void
language plpgsql as $drop$
declare
  v_prefix text := 'meaning_codes' || p_suffix;
  v_store text := case when p_suffix = '' then 'embeddings' else 'embedding_set_rows' end;
  v_trigger text;
begin
  if p_suffix !~ '^(_s[1-9][0-9]*)?$' then
    raise exception 'meaning_codes_drop_set: % is no set suffix (the current set''s is empty, another set''s is _s and its id)', pg_catalog.quote_literal(p_suffix);
  end if;
  if pg_catalog.to_regclass('public.' || v_store) is not null then
    foreach v_trigger in array array['_a_insert', '_b_update', '_d_delete', '_e_truncate'] loop
      execute pg_catalog.format('drop trigger if exists %I on public.%I', v_prefix || v_trigger, v_store);
    end loop;
  end if;
  execute pg_catalog.format('drop function if exists public.%I(), public.%I(), public.%I(), public.%I()',
    v_prefix || '_inserted', v_prefix || '_updated', v_prefix || '_deleted', v_prefix || '_truncated');
  execute pg_catalog.format('drop function if exists public.%I(text[], text[]), public.%I(text[], text[])',
    v_prefix || '_write', v_prefix || '_forget');
  execute pg_catalog.format('drop table if exists public.%I, public.%I, public.%I',
    'meaning_codes_comment' || p_suffix, 'meaning_codes_document' || p_suffix, 'meaning_halfvecs' || p_suffix);
  delete from public.meaning_codes_sets where suffix = p_suffix;
end;
$drop$;

-- The current set: meaning_codes_create_set('', null, 'embeddings', null, 1536)'s objects, as the
-- header says.
create table public.meaning_codes_comment (
  id text primary key,
  owner_id uuid not null,
  issue_key text,
  project_key text not null,
  author_id text,
  model text not null,
  embedded_at timestamptz not null,
  bits bit(1536) storage plain not null
) with (autovacuum_vacuum_insert_scale_factor = 0.01, autovacuum_vacuum_scale_factor = 0.02,
        autovacuum_analyze_scale_factor = 0.02);
create index meaning_codes_comment_project on public.meaning_codes_comment (project_key, model, author_id);
create index meaning_codes_comment_author on public.meaning_codes_comment (author_id, model);
create index meaning_codes_comment_issue on public.meaning_codes_comment (issue_key, model) where issue_key is not null;
create index meaning_codes_comment_owner on public.meaning_codes_comment (owner_id, model);
create index meaning_codes_comment_embedded on public.meaning_codes_comment (model, embedded_at);

create table public.meaning_codes_document (
  id text primary key,
  owner_id uuid not null,
  issue_key text,
  project_key text not null,
  author_id text,
  model text not null,
  embedded_at timestamptz not null,
  bits bit(1536) storage plain not null
) with (autovacuum_vacuum_insert_scale_factor = 0.01, autovacuum_vacuum_scale_factor = 0.02,
        autovacuum_analyze_scale_factor = 0.02);
create index meaning_codes_document_project on public.meaning_codes_document (project_key, model, author_id);
create index meaning_codes_document_author on public.meaning_codes_document (author_id, model);
create index meaning_codes_document_issue on public.meaning_codes_document (issue_key, model) where issue_key is not null;
create index meaning_codes_document_owner on public.meaning_codes_document (owner_id, model);
create index meaning_codes_document_embedded on public.meaning_codes_document (model, embedded_at);

create table public.meaning_halfvecs (
  kind text not null check (kind in ('comment_block', 'document_block')),
  id text storage main not null,
  embedding public.halfvec(1536) storage plain not null,
  covers text[] storage main,
  primary key (kind, id)
);

create function public.meaning_codes_forget(p_kinds text[], p_ids text[]) returns void
language sql as $body$
  with keys as (select distinct k.kind, k.id from unnest(p_kinds, p_ids) as k (kind, id)),
  comments as (delete from public.meaning_codes_comment c using keys k where k.kind = 'comment_block' and c.id = k.id),
  documents as (delete from public.meaning_codes_document c using keys k where k.kind = 'document_block' and c.id = k.id)
  delete from public.meaning_halfvecs h using keys k where h.kind = k.kind and h.id = k.id;
$body$;

create function public.meaning_codes_write(p_kinds text[], p_ids text[]) returns void
language sql as $body$
  with keys as (
    select distinct k.kind, k.id from unnest(p_kinds, p_ids) as k (kind, id)
     where k.kind in ('comment_block', 'document_block')
  ), owned as materialized (
    select e.kind, e.id, e.model as model, e.embedded_at, e.covers, e.embedding,
           o.owner_id, o.issue_key, o.project_key, o.author_id
      from keys k
      join public.embeddings e on e.kind = k.kind and e.id = k.id
      cross join lateral public.meaning_code_owner(e.kind, e.id) o
     where e.embedding is not null and e.model is not null and e.embedded_at is not null
  ), unowned as materialized (
    select k.kind, k.id from keys k where not exists (select 1 from owned w where w.kind = k.kind and w.id = k.id)
  ), forget_comments as (
    delete from public.meaning_codes_comment c using unowned u where u.kind = 'comment_block' and c.id = u.id
  ), forget_documents as (
    delete from public.meaning_codes_document c using unowned u where u.kind = 'document_block' and c.id = u.id
  ), forget_halves as (
    delete from public.meaning_halfvecs h using unowned u where h.kind = u.kind and h.id = u.id
  ), code_comments as (
    insert into public.meaning_codes_comment as c (id, owner_id, issue_key, project_key, author_id, model, embedded_at, bits)
    select id, owner_id, issue_key, project_key, author_id, model, embedded_at, public.binary_quantize(embedding)::bit(1536)
      from owned where kind = 'comment_block'
    on conflict (id) do update
      set owner_id = excluded.owner_id, issue_key = excluded.issue_key, project_key = excluded.project_key,
          author_id = excluded.author_id, model = excluded.model, embedded_at = excluded.embedded_at, bits = excluded.bits
      where (c.owner_id, c.issue_key, c.project_key, c.author_id, c.model, c.embedded_at, c.bits)
            is distinct from (excluded.owner_id, excluded.issue_key, excluded.project_key, excluded.author_id,
                              excluded.model, excluded.embedded_at, excluded.bits)
  ), code_documents as (
    insert into public.meaning_codes_document as c (id, owner_id, issue_key, project_key, author_id, model, embedded_at, bits)
    select id, owner_id, issue_key, project_key, author_id, model, embedded_at, public.binary_quantize(embedding)::bit(1536)
      from owned where kind = 'document_block'
    on conflict (id) do update
      set owner_id = excluded.owner_id, issue_key = excluded.issue_key, project_key = excluded.project_key,
          author_id = excluded.author_id, model = excluded.model, embedded_at = excluded.embedded_at, bits = excluded.bits
      where (c.owner_id, c.issue_key, c.project_key, c.author_id, c.model, c.embedded_at, c.bits)
            is distinct from (excluded.owner_id, excluded.issue_key, excluded.project_key, excluded.author_id,
                              excluded.model, excluded.embedded_at, excluded.bits)
  )
  insert into public.meaning_halfvecs as h (kind, id, embedding, covers)
  select kind, id, embedding::public.halfvec(1536), covers from owned
  on conflict (kind, id) do update
    set embedding = excluded.embedding, covers = excluded.covers
    where (h.embedding, h.covers) is distinct from (excluded.embedding, excluded.covers);
$body$;

create function public.meaning_codes_inserted() returns trigger
language plpgsql as $body$
declare
  v_kinds text[];
  v_ids text[];
begin
  select array_agg(n.kind), array_agg(n.id) into v_kinds, v_ids
    from new_rows n
   where n.kind in ('comment_block', 'document_block') and n.embedding is not null;
  if v_kinds is not null then
    perform public.meaning_codes_write(v_kinds, v_ids);
  end if;
  return null;
end;
$body$;

create function public.meaning_codes_updated() returns trigger
language plpgsql as $body$
declare
  v_kinds text[];
  v_ids text[];
begin
  select array_agg(g.kind), array_agg(g.id) into v_kinds, v_ids
    from (select o.kind, o.id from old_rows o where o.kind in ('comment_block', 'document_block')
          except
          select n.kind, n.id from new_rows n where n.kind in ('comment_block', 'document_block')) g;
  if v_kinds is not null then
    perform public.meaning_codes_forget(v_kinds, v_ids);
  end if;
  select array_agg(c.kind), array_agg(c.id) into v_kinds, v_ids
    from (select n.kind, n.id, n.model, n.embedded_at, pg_catalog.pg_column_toast_chunk_id(n.embedding),
                 case when pg_catalog.pg_column_toast_chunk_id(n.embedding) is null then n.embedding::text end
            from new_rows n where n.kind in ('comment_block', 'document_block')
          except
          select o.kind, o.id, o.model, o.embedded_at, pg_catalog.pg_column_toast_chunk_id(o.embedding),
                 case when pg_catalog.pg_column_toast_chunk_id(o.embedding) is null then o.embedding::text end
            from old_rows o where o.kind in ('comment_block', 'document_block')) c;
  if v_kinds is not null then
    perform public.meaning_codes_write(v_kinds, v_ids);
  end if;
  update public.meaning_halfvecs h set covers = c.covers
    from (select n.kind, n.id, n.covers from new_rows n
           where n.kind in ('comment_block', 'document_block') and n.embedding is not null
          except
          select o.kind, o.id, o.covers from old_rows o where o.kind in ('comment_block', 'document_block')) c
   where h.kind = c.kind and h.id = c.id and h.covers is distinct from c.covers;
  select array_agg(c.kind), array_agg(c.id) into v_kinds, v_ids
    from (select n.kind, n.id, n.covers from new_rows n
           where n.kind in ('comment_block', 'document_block') and n.embedding is not null
          except
          select o.kind, o.id, o.covers from old_rows o where o.kind in ('comment_block', 'document_block')) c
   where not exists (select 1 from public.meaning_halfvecs h where h.kind = c.kind and h.id = c.id);
  if v_kinds is not null then
    perform public.meaning_codes_write(v_kinds, v_ids);
  end if;
  return null;
end;
$body$;

create function public.meaning_codes_deleted() returns trigger
language plpgsql as $body$
declare
  v_kinds text[];
  v_ids text[];
begin
  select array_agg(o.kind), array_agg(o.id) into v_kinds, v_ids
    from old_rows o
   where o.kind in ('comment_block', 'document_block');
  if v_kinds is not null then
    perform public.meaning_codes_forget(v_kinds, v_ids);
  end if;
  return null;
end;
$body$;

create function public.meaning_codes_truncated() returns trigger
language plpgsql as $body$
begin
  truncate public.meaning_codes_comment, public.meaning_codes_document, public.meaning_halfvecs;
  return null;
end;
$body$;

-- meaning_owner_removed deletes a removed document's windows from each set's source. It never
-- waits on a window row another transaction holds, because no order of taking them is shared with
-- every writer of embeddings: the queue's commit, renewal and retry write a batch of rows in
-- whatever order the plan of `update ... from unnest(...)` walks them - the claim's key order
-- through embeddings_pkey on a large table, the heap's order through a hash join on a small one -
-- and a removal that waited for one of a document's windows while holding another could close a
-- cycle with such a batch (TestARemovalBesideAStoreDoesNotDeadlock, api, measured it: 40P01 in 2
-- of 10 runs with the windows taken in key order and stored against it). So it takes them all or
-- none: inside a subtransaction it locks every window of the document `for update skip locked`,
-- and where any is held it rolls the subtransaction back, which lets go of the ones it took, so the
-- writer holding the other goes on and commits, and it tries again a few milliseconds later.
--
-- The tries are no lock wait Postgres can see, so lock_timeout would not end them; the function
-- ends them itself, at the transaction's own lock_timeout (the removal route sets 5 s), or at
-- 5 s where lock_timeout is 0, and then raises lock_not_available (55P03), the error a lock wait
-- past lock_timeout raises, so the removal rolls back with nothing removed as it would after
-- waiting that long for any other lock (api/artifact_removal.go answers it 500, and the removal
-- sent again once the holder lets go removes the document). The removal holds the document's owner
-- lock, so no window of the document is added meanwhile. The reads use embeddings_window_owner,
-- as refs' windowsStatement does: the kind list matches the index's predicate. The delete of
-- embedding_set_rows runs only where a set of that store is registered, and so only once that
-- table exists.
create function public.meaning_owner_removed() returns trigger
language plpgsql as $body$
declare
  v_sets boolean := exists (select 1 from public.meaning_codes_sets s where s.store = 'embedding_set_rows');
  v_bound_ms bigint := coalesce(nullif((select s.setting::bigint from pg_catalog.pg_settings s where s.name = 'lock_timeout'), 0), 5000);
  v_deadline timestamptz := pg_catalog.clock_timestamp() + v_bound_ms * interval '1 millisecond';
  v_tries integer := 0;
begin
  loop
    begin
      if (select count(*) from public.embeddings
           where kind = 'document_block'
             and kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
             and split_part(id, '#', 1) = old.id::text)
         <> (select count(*) from (select 1 from public.embeddings
                                    where kind = 'document_block'
                                      and kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
                                      and split_part(id, '#', 1) = old.id::text
                                      for update skip locked) held) then
        raise exception 'a window of the removed document is held' using errcode = 'MC001';
      end if;
      -- Nested, not `v_sets and ...`: PL/pgSQL plans an expression whole, so the read of
      -- embedding_set_rows may stand only where the branch runs, after that table exists.
      if v_sets then
        if (select count(*) from public.embedding_set_rows
             where kind = 'document_block'
               and kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
               and split_part(id, '#', 1) = old.id::text)
           <> (select count(*) from (select 1 from public.embedding_set_rows
                                      where kind = 'document_block'
                                        and kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
                                        and split_part(id, '#', 1) = old.id::text
                                        for update skip locked) held) then
          raise exception 'a window of the removed document is held' using errcode = 'MC001';
        end if;
      end if;
      delete from public.embeddings
       where kind = 'document_block'
         and kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
         and split_part(id, '#', 1) = old.id::text;
      if v_sets then
        delete from public.embedding_set_rows
         where kind = 'document_block'
           and kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
           and split_part(id, '#', 1) = old.id::text;
      end if;
      return null;
    exception when sqlstate 'MC001' then
      if pg_catalog.clock_timestamp() >= v_deadline then
        raise exception 'could not take every window of the removed document % within % ms', old.id, v_bound_ms
          using errcode = 'lock_not_available',
                hint = 'Another transaction held one of its windows for that long; the removal sent again once it lets go removes the document.';
      end if;
      v_tries := v_tries + 1;
      perform pg_catalog.pg_sleep(least(0.002 * v_tries, 0.05,
        extract(epoch from v_deadline - pg_catalog.clock_timestamp())::double precision));
    end;
  end loop;
end;
$body$;

create trigger meaning_owner_removed after delete on public.artifacts for each row
  when (old.kind = 'doc') execute function public.meaning_owner_removed();

create trigger meaning_codes_a_insert after insert on public.embeddings
  referencing new table as new_rows for each statement execute function public.meaning_codes_inserted();
create trigger meaning_codes_b_update after update on public.embeddings
  referencing old table as old_rows new table as new_rows for each statement execute function public.meaning_codes_updated();
create trigger meaning_codes_d_delete after delete on public.embeddings
  referencing old table as old_rows for each statement execute function public.meaning_codes_deleted();
create trigger meaning_codes_e_truncate after truncate on public.embeddings
  for each statement execute function public.meaning_codes_truncated();
