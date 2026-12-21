-- 20261220224510_document_search_chunks.up.sql - a document's search lexemes written in chunks by
-- queued passes and read once complete, so no version insert enters a document's lexemes in a GIN.
--
-- A version insert upserted its document's document_search row (20261101182454), whose new vector
-- took one document_search_vector entry for each of its lexemes inside the save's transaction:
-- about 5.5 s cold for the largest spec and for a 1 MiB document, with fastupdate off
-- (20261209161923).
--
-- Once the cutover is set (document_search_cutover.cut_at) the version trigger writes one queue row,
-- document_search_owed, and nothing else. A pass (store.BuildOwedDocumentSearch) splits the queued
-- version's vector into hash buckets of whole lexemes (document_search_buckets: K, the smallest power
-- of two that holds at most half the lexeme budget a bucket; document_search_bucket), plans the
-- digest of each bucket (document_search_plan, into document_search_builds), writes each bucket not
-- yet stored as a stripped tsvector chunk under the chunk GIN (document_search_chunk_pass: whole
-- buckets while their lexemes stay within the budget), and swaps the document's complete state, its
-- version and the digest of each bucket, in one row write (document_search_swap). A bucket whose
-- digest a stored chunk already holds is not written again, so an edit writes the one or two chunks
-- its new and lost lexemes fall in.
--
-- A reader takes a document from document_search_state while the state's number is at least its
-- document_search row's, else from that row. Of the documents read from their states it takes those
-- whose state's chunks hold every word document_search_words gives the query, so a word read once in
-- the chunk GIN narrows the read to the documents holding them all; it reads document_search's GIN
-- for the rest. It tests a match on the version's own artifact_versions.search only where the words
-- alone do not decide it, and ranks on that vector, the bytes document_search.search held for it.
-- document_search_current is that rule as a view for a reader that reads no GIN. A chunk a pass has
-- written is read only once a swap names it, so a reader answers a document by its previous complete
-- version until its build swaps.
--
-- Before the cutover the trigger writes document_search as 20261101182454 did as well, so a process of
-- the release before reads and writes as it does today. The cutover waits until no process of an
-- earlier build is in the fleet (server_process_document_search_chunks, written with each process's
-- server_processes row) and cut_refused_at is null. The fill (fill_cursor, filled_at) builds each
-- document whose state is behind its document_search row once every transaction older than
-- migration_xid has ended.
--
-- The state trigger queues the term statistics and the search table only when a swap changes the
-- version a document is read at: before the cutover document_search's own triggers queue each save,
-- and a swap to the version that row already holds queues nothing.
--
-- The rebuild columns are envoy-dispatch document-search-rebuild's (store.StepDocumentSearchRebuild),
-- which makes document_search current again online before a rollback past the cutover: while
-- rebuild_started_at is set the version trigger writes each version into document_search_rebuild,
-- a table the rebuild creates and swaps in as document_search.
--
-- hashtextextended is internal to PostgreSQL and may change in a major version; only a pass computes a
-- bucket, and a reader matches stored digests alone, so a change makes the next build of each
-- document write all its buckets once.
--
-- Locks: every table, index and trigger is new; the view reads document_search and artifact_versions
-- under ACCESS SHARE; replacing artifact_versions_document_search() writes pg_proc and locks no table.
-- Rolling back before the cutover is an image rollback; after it, document-search-rebuild first (the
-- down file says why).
create table document_search_owed (
  artifact_id uuid primary key,
  number integer not null,
  owed_at timestamptz not null,
  next_attempt_at timestamptz not null,
  attempts integer not null default 0
);
create index document_search_owed_due on document_search_owed (next_attempt_at);

create table document_search_builds (
  artifact_id uuid primary key,
  number integer not null,
  created_at timestamptz not null,
  owed_at timestamptz not null,
  buckets integer not null,
  digests bytea[] not null,
  sizes integer[] not null
);

create table document_search_chunks (
  artifact_id uuid not null,
  buckets integer not null,
  bucket integer not null,
  digest bytea not null,
  lexemes tsvector not null,
  primary key (artifact_id, buckets, bucket, digest)
);
create index document_search_chunks_lexemes on document_search_chunks using gin (lexemes) with (fastupdate = off);

create table document_search_state (
  artifact_id uuid primary key,
  number integer not null,
  created_at timestamptz not null,
  buckets integer not null,
  digests bytea[] not null,
  swapped_at timestamptz not null
);
create index document_search_state_created_at on document_search_state (created_at);

create table document_search_cutover (
  one boolean primary key default true check (one),
  migration_xid xid8 not null default pg_current_xact_id(),
  fill_cursor uuid,
  filled_at timestamptz,
  cut_at timestamptz,
  cut_refused_at timestamptz,
  rebuild_xid xid8,
  rebuild_started_at timestamptz,
  rebuild_cursor uuid,
  rebuild_filled_at timestamptz
);
insert into document_search_cutover default values;

create table server_process_document_search_chunks (
  instance uuid primary key,
  document_search_chunks bigint not null
);

create function document_search_buckets(p_lexemes integer, p_budget integer) returns integer
language sql immutable parallel safe as $$
  select (1 << min(k))::integer from generate_series(0, 24) k
   where (1 << k) >= greatest(1, ceil(2.0 * p_lexemes / p_budget))
$$;

create function document_search_bucket(p_lexeme text, p_buckets integer) returns integer
language sql immutable parallel safe as $$
  select ((hashtextextended(p_lexeme, 0) & 9223372036854775807) % p_buckets)::integer
$$;

-- A bucket's digest is the md5 of its lexemes in byte order, null for an empty bucket.
create function document_search_plan(p_artifact uuid, p_number integer, p_budget integer)
returns table (plan_buckets integer, plan_digests bytea[], plan_sizes integer[])
language sql stable as $$
  with v as (select search from artifact_versions where artifact_id = p_artifact and number = p_number),
  k as (select document_search_buckets(length(v.search), p_budget) as n from v),
  lex as (select document_search_bucket(l, k.n) as bucket, l from v, k, unnest(tsvector_to_array(v.search)) l),
  per as (select lex.bucket, decode(md5(string_agg(lex.l, ' ' order by lex.l collate "C")), 'hex') as digest, count(*)::integer as n
            from lex group by lex.bucket)
  select k.n, array_agg(per.digest order by g), array_agg(coalesce(per.n, 0) order by g)
    from k cross join generate_series(0, k.n - 1) g left join per on per.bucket = g
   group by k.n
$$;

-- Writes the next buckets of the document's build that no stored chunk holds, whole, while their
-- lexemes stay within p_budget, the first one whatever its size.
create function document_search_chunk_pass(p_artifact uuid, p_budget integer)
returns table (written_buckets integer, written_lexemes integer, remaining_buckets integer)
language sql as $$
  with b as (select * from document_search_builds where artifact_id = p_artifact),
  todo as (
    select g as bucket, b.digests[g + 1] as digest, b.sizes[g + 1] as n
      from b cross join generate_series(0, b.buckets - 1) g
     where b.sizes[g + 1] > 0
       and not exists (select 1 from document_search_chunks c
                        where c.artifact_id = p_artifact and c.buckets = b.buckets and c.bucket = g and c.digest = b.digests[g + 1])),
  take as (
    select t.bucket, t.digest from (
      select todo.bucket, todo.digest, sum(todo.n) over (order by todo.bucket) as running, min(todo.bucket) over () as first_bucket from todo) t
     where t.running <= p_budget or t.bucket = t.first_bucket),
  lex as (
    select document_search_bucket(l, b.buckets) as bucket, l
      from b join artifact_versions v on v.artifact_id = b.artifact_id and v.number = b.number
      cross join unnest(tsvector_to_array(v.search)) l),
  ins as (
    insert into document_search_chunks (artifact_id, buckets, bucket, digest, lexemes)
    select p_artifact, b.buckets, take.bucket, take.digest, array_to_tsvector(array_agg(lex.l))
      from b cross join take join lex on lex.bucket = take.bucket
     group by b.buckets, take.bucket, take.digest
    on conflict do nothing
    returning document_search_chunks.bucket)
  select (select count(*) from ins)::integer,
         (select coalesce(sum(b.sizes[ins.bucket + 1]), 0) from ins, b)::integer,
         ((select count(*) from todo) - (select count(*) from ins))::integer
$$;

-- Swaps the build in as the document's state once every non-empty bucket's chunk is stored. The
-- lock on the document's document_search row orders this swap's queue rows (the state trigger's)
-- after any save's that writes that row.
create function document_search_swap(p_artifact uuid) returns table (swapped boolean, missing integer)
language plpgsql as $$
declare
  b document_search_builds;
  m integer;
  n integer;
begin
  select * into b from document_search_builds where artifact_id = p_artifact for update;
  if not found then
    return query select false, -1;
    return;
  end if;
  perform 1 from document_search where artifact_id = p_artifact for update;
  select count(*) into m from generate_series(0, b.buckets - 1) g
   where b.sizes[g + 1] > 0
     and not exists (select 1 from document_search_chunks c
                      where c.artifact_id = p_artifact and c.buckets = b.buckets and c.bucket = g and c.digest = b.digests[g + 1]);
  if m > 0 then
    return query select false, m;
    return;
  end if;
  insert into document_search_state (artifact_id, number, created_at, buckets, digests, swapped_at)
  values (b.artifact_id, b.number, b.created_at, b.buckets, b.digests, clock_timestamp())
  on conflict (artifact_id) do update
     set number = excluded.number, created_at = excluded.created_at, buckets = excluded.buckets,
         digests = excluded.digests, swapped_at = excluded.swapped_at
   where excluded.number >= document_search_state.number;
  get diagnostics n = row_count;
  delete from document_search_chunks c using document_search_state s
   where s.artifact_id = p_artifact and c.artifact_id = p_artifact
     and (c.buckets <> s.buckets or c.digest is distinct from s.digests[c.bucket + 1]);
  delete from document_search_builds where artifact_id = p_artifact;
  delete from document_search_owed where artifact_id = p_artifact and number <= b.number and owed_at <= b.owed_at;
  return query select n > 0, 0;
end;
$$;

-- The words a reader reads the chunk GIN by for p_query, and whether the chunks alone decide its
-- match. A query of plain lexemes and one operator, & or |, is exact: a document matches it exactly
-- when the chunks its state names hold every lexeme, or one of them; its words are its lexemes, or
-- the query itself. Any other query is tested on each candidate's vector. Its words are each lexeme
-- every match holds, with its weight dropped, since a chunk is stripped, and its prefix kept: a
-- lexeme of querytree's query, which reads a negated part as true, with each phrase operator made &,
-- that the query, its marks dropped, does not match without. Where every match holds none, its one
-- word is all its lexemes or-ed. words is null where querytree is T, so no word an index answers
-- narrows the read.
create function document_search_words(p_query tsquery, out exact boolean, out words tsquery[])
language plpgsql immutable parallel safe as $$
declare
  operand constant text := '''(?:[^'']|'''')*''';
  query constant text := p_query::text;
  tree text;
  formula text := '';
  atoms text[] := '{}';
  prefixed text[] := '{}';
  token text[];
begin
  if numnode(p_query) = 0 then
    exact := true;
    words := '{}';
    return;
  end if;
  if query ~ ('^' || operand || '( & ' || operand || ')*$') then
    exact := true;
    words := array(select distinct m[1]::tsquery from regexp_matches(query, '(' || operand || ')', 'g') m);
    return;
  end if;
  if query ~ ('^' || operand || '( \| ' || operand || ')*$') then
    exact := true;
    words := array[p_query];
    return;
  end if;
  exact := false;
  tree := querytree(p_query);
  if tree = 'T' then
    return;
  end if;
  for token in select regexp_matches(tree, '(' || operand || ')(:[*A-D]+)?|(<[0-9]*-?>)|([&|()])', 'g') loop
    if token[1] is not null then
      formula := formula || ' ' || token[1];
      if not token[1] = any(atoms) then
        atoms := atoms || token[1];
      end if;
      if token[2] like '%*%' and not token[1] = any(prefixed) then
        prefixed := prefixed || token[1];
      end if;
    elsif token[3] is not null then
      formula := formula || ' &';
    else
      formula := formula || ' ' || token[4];
    end if;
  end loop;
  words := array(
    select (a || case when a = any(prefixed) then ':*' else '' end)::tsquery
      from unnest(atoms) a
     where not (coalesce((select string_agg(o, ' ') from unnest(atoms) o where o <> a), '')::tsvector @@ formula::tsquery));
  if cardinality(words) = 0 then
    words := array[(select string_agg(a || case when a = any(prefixed) then ':*' else '' end, ' | ') from unnest(atoms) a)::tsquery];
  end if;
end;
$$;

-- A state's version is never deleted before its artifact, so the left join reads it whenever it is
-- named, and a reader that takes no search column reads no version: the planner drops a left join
-- on a unique key whose columns nothing reads.
create view document_search_current as
select s.artifact_id, s.number, s.created_at, v.search
  from document_search_state s
  left join artifact_versions v on v.artifact_id = s.artifact_id and v.number = s.number
 where not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)
union all
select d.artifact_id, d.number, d.created_at, d.search
  from document_search d
 where not exists (select 1 from document_search_state s where s.artifact_id = d.artifact_id and s.number >= d.number);

-- old_search is the vector the document was read at before the swap: its old state's version, or its
-- document_search row while that was the one read; null for its first.
create function document_search_state_queue() returns trigger language plpgsql as $$
declare
  legacy_number integer;
  old_number integer;
  old_vector tsvector;
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values ('document', old.artifact_id::text);
    return null;
  end if;
  select number into legacy_number from document_search where artifact_id = new.artifact_id;
  if legacy_number is not null and new.number < legacy_number then
    return null;
  end if;
  if tg_op = 'UPDATE' and (legacy_number is null or old.number >= legacy_number) then
    old_number := old.number;
    if old_number <> new.number then
      select search into old_vector from artifact_versions where artifact_id = new.artifact_id and number = old_number;
    end if;
  elsif legacy_number is not null then
    old_number := legacy_number;
    if old_number <> new.number then
      select search into old_vector from document_search where artifact_id = new.artifact_id;
    end if;
  end if;
  if old_number is null or old_number <> new.number then
    insert into search_term_queue (kind, artifact_id, old_search)
    values ('document', new.artifact_id, case when old_number is null then null else coalesce(old_vector, ''::tsvector) end);
    insert into search_items_queue (kind, item_id) values ('document', new.artifact_id::text);
  end if;
  return null;
end;
$$;
create trigger document_search_state_queue after insert or update or delete on document_search_state
  for each row execute function document_search_state_queue();

create or replace function artifact_versions_document_search() returns trigger language plpgsql as $$
declare
  v_cutover document_search_cutover;
begin
  select * into v_cutover from document_search_cutover;
  if v_cutover.cut_at is null then
    insert into document_search (artifact_id, number, created_at, search)
    values (new.artifact_id, new.number, new.created_at, new.search)
    on conflict (artifact_id) do update
       set number = excluded.number, created_at = excluded.created_at, search = excluded.search
     where excluded.number >= document_search.number;
  end if;
  -- A rebuild that swaps its table in as document_search after this read of the cutover row has
  -- renamed document_search_rebuild away, and the version goes into the table it became.
  if v_cutover.rebuild_started_at is not null then
    begin
      insert into document_search_rebuild (artifact_id, number, created_at, search)
      values (new.artifact_id, new.number, new.created_at, new.search)
      on conflict (artifact_id) do update
         set number = excluded.number, created_at = excluded.created_at, search = excluded.search
       where excluded.number >= document_search_rebuild.number;
    exception when undefined_table then
      insert into document_search (artifact_id, number, created_at, search)
      values (new.artifact_id, new.number, new.created_at, new.search)
      on conflict (artifact_id) do update
         set number = excluded.number, created_at = excluded.created_at, search = excluded.search
       where excluded.number >= document_search.number;
    end;
  end if;
  insert into document_search_owed (artifact_id, number, owed_at, next_attempt_at)
  values (new.artifact_id, new.number, clock_timestamp(), clock_timestamp())
  on conflict (artifact_id) do update
     set number = excluded.number, owed_at = excluded.owed_at, next_attempt_at = excluded.next_attempt_at, attempts = 0
   where excluded.number >= document_search_owed.number;
  return null;
end;
$$;
