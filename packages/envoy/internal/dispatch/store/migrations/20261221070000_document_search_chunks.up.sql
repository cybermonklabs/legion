-- 20261221070000_document_search_chunks.up.sql - an owner's search lexemes written in chunks by
-- queued passes and read once complete, so no write enters an owner's lexemes in a GIN inside its own
-- transaction. An owner is (kind, id): a document, 'document' and its artifact id as text, or an item
-- of search_items over its lexeme bound, its kind ('issue', 'comment', 'ask', 'message') and its id
-- there, whose owed rows search_items_chunk_owed (20261223041226) and the item fill write.
--
-- A version insert upserted its document's document_search row (20261101182454), whose new vector
-- took one document_search_vector entry for each of its lexemes inside the save's transaction:
-- about 5.5 s cold for the largest spec and for a 1 MiB document, with fastupdate off
-- (20261209161923).
--
-- Once the document family's cutover is set (search_chunk_cutover.cut_at) the version trigger writes
-- one owed row, search_chunk_owed, and nothing else. A build (store.BuildOwedSearchChunks) reads the
-- owner's vector once (search_chunk_source), splits it into hash buckets of whole lexemes
-- (search_chunk_buckets: K, the smallest power of two that holds at most half the lexeme budget a
-- bucket; search_chunk_bucket), plans the digest of each bucket (search_chunk_plan, into
-- search_chunk_builds, with the vector it read), writes each bucket not yet stored as a stripped
-- tsvector chunk under the chunk GIN (search_chunk_pass: whole buckets of that vector while their
-- lexemes stay within the budget), and swaps the owner's complete state, its version and the digest
-- of each bucket, in one row write (search_chunk_swap). A bucket whose digest a stored chunk already
-- holds is not written again, so an edit writes the one or two chunks its new and lost lexemes fall
-- in.
--
-- search_chunk_owed is written by insert alone outside the passes: a writer adds a row for each
-- write, and only a pass updates its rows (a claim) or deletes them (the swap deletes the rows its
-- plan read). So a write never waits for a pass that holds an owner's earlier rows.
--
-- A reader takes a document from its state while the state's number is at least its document_search
-- row's, else from that row. Of the documents read from their states it takes those whose state's
-- chunks hold every word search_chunk_words gives the query, so a word read once in the chunk GIN
-- narrows the read to the documents holding them all; it reads document_search's GIN for the rest.
-- It tests a match on the version's own artifact_versions.search only where the words alone do not
-- decide it, and ranks on that vector, the bytes document_search.search held for it.
-- document_search_current is that rule as a view for a reader that reads no GIN. A chunk a pass has
-- written is read only once a swap names it, so a reader answers a document by its previous complete
-- version until its build swaps.
--
-- Before the cutover the trigger writes document_search as 20261101182454 did as well, so a process of
-- the release before reads and writes as it does today. The cutover waits until no process of an
-- earlier build is in the fleet (server_process_search_chunks, written with each process's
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
-- owner write all its buckets once.
--
-- Locks: every table, index and trigger is new; the view reads document_search and artifact_versions
-- under ACCESS SHARE; replacing artifact_versions_document_search() writes pg_proc and locks no table.
-- Rolling back before the cutover is an image rollback; after it, document-search-rebuild first (the
-- down file says why).
create table search_chunk_owed (
  seq bigint generated always as identity primary key,
  kind text not null check (kind in ('document', 'issue', 'comment', 'ask', 'message')),
  id text not null,
  number integer,
  -- An item's vector as the write that owed it left the row; null for a document, whose source is
  -- its version, for a delete, and for the item fill's row, which says nothing of the vector.
  vector tsvector,
  owed_at timestamptz not null,
  next_attempt_at timestamptz not null,
  attempts integer not null default 0
);
create index search_chunk_owed_due on search_chunk_owed (next_attempt_at);
create index search_chunk_owed_owner on search_chunk_owed (kind, id);

-- seen is the owed rows the plan read: the swap deletes those alone, so a write after the plan
-- leaves its row for the next build. vector is the source as the plan read it, which every pass
-- splits, so a chunk holds the lexemes of the digest it is stored under even where the source has
-- changed since. version is the highest owed row the plan read: an item's rows are owed by writes
-- that each hold the search items key to their commit, so a higher owed row is a later write, and a
-- state write takes an item's state to no lower version.
create table search_chunk_builds (
  kind text not null,
  id text not null,
  number integer,
  version bigint not null,
  created_at timestamptz,
  seen bigint[] not null,
  project_key text not null default '',
  vector tsvector not null,
  buckets integer not null,
  digests bytea[] not null,
  sizes integer[] not null,
  primary key (kind, id)
);

create table search_chunks (
  kind text not null,
  id text not null,
  project_key text not null default '',
  buckets integer not null,
  bucket integer not null,
  digest bytea not null,
  lexemes tsvector not null,
  primary key (kind, id, project_key, buckets, bucket, digest)
);
create index search_chunks_document_lexemes on search_chunks using gin (lexemes) with (fastupdate = off)
  where kind = 'document';
-- An item's chunks are read inside a project, as the related-item check reads a project's posts.
create index search_chunks_item_lexemes on search_chunks using gin (project_key, lexemes) with (fastupdate = off)
  where kind <> 'document';

-- artifact_id is a document's key as its readers join it, so a probe from artifacts reads one index
-- entry rather than casting every state's id.
create table search_chunk_state (
  kind text not null,
  id text not null,
  artifact_id uuid generated always as (case when kind = 'document' then id::uuid end) stored,
  number integer,
  version bigint not null default 0,
  created_at timestamptz,
  project_key text not null default '',
  buckets integer not null,
  digests bytea[] not null,
  -- An item's vector as its build's plan read it, which a reader tests a match on where the chunks
  -- alone do not decide it; null for a document, whose vector is its version's.
  vector tsvector,
  swapped_at timestamptz not null,
  primary key (kind, id)
);
create unique index search_chunk_state_artifact on search_chunk_state (artifact_id) where kind = 'document';
create index search_chunk_state_created_at on search_chunk_state (created_at) where kind = 'document';

create table search_chunk_cutover (
  family text primary key check (family in ('document', 'item')),
  migration_xid xid8 not null default pg_current_xact_id(),
  fill_cursor text,
  filled_at timestamptz,
  cut_at timestamptz,
  cut_refused_at timestamptz,
  rebuild_xid xid8,
  rebuild_started_at timestamptz,
  rebuild_cursor text,
  rebuild_filled_at timestamptz
);
insert into search_chunk_cutover (family) values ('document'), ('item');

create table server_process_search_chunks (
  instance uuid primary key,
  search_chunks bigint not null
);

create function search_chunk_buckets(p_lexemes integer, p_budget integer) returns integer
language sql immutable parallel safe as $$
  select (1 << min(k))::integer from generate_series(0, 24) k
   where (1 << k) >= greatest(1, ceil(2.0 * p_lexemes / p_budget))
$$;

create function search_chunk_bucket(p_lexeme text, p_buckets integer) returns integer
language sql immutable parallel safe as $$
  select ((hashtextextended(p_lexeme, 0) & 9223372036854775807) % p_buckets)::integer
$$;

-- What an owner's build splits: present is whether the owner's source stands, vector its vector,
-- created_at the time its readers window it by, and project_key the project its chunks are keyed by.
-- A document's source is its version p_number. An item's is its search_items row, and its vector the
-- latest of its owed rows that holds one, else the row's own: an owed row with a vector is a write's
-- (the worker's or search_items_chunk_owed's), each holding the search items key to its commit, so
-- the latest by seq is the latest write.
create function search_chunk_source(p_kind text, p_id text, p_number integer,
  out present boolean, out vector tsvector, out created_at timestamptz, out project_key text)
language plpgsql stable as $$
begin
  present := false;
  project_key := '';
  if p_kind = 'document' then
    select true, v.search, v.created_at into present, vector, created_at
      from artifact_versions v where v.artifact_id = p_id::uuid and v.number = p_number;
  else
    select true, coalesce((select o.vector from search_chunk_owed o
                            where o.kind = p_kind and o.id = p_id and o.vector is not null
                            order by o.seq desc limit 1), s.search),
           coalesce(s.project_key, '')
      into present, vector, project_key
      from search_items s where s.kind = p_kind and s.id = p_id;
  end if;
  present := coalesce(present, false);
  project_key := coalesce(project_key, '');
end;
$$;

-- A bucket's digest is the md5 of its lexemes in byte order, null for an empty bucket.
create function search_chunk_plan(p_vector tsvector, p_budget integer)
returns table (plan_buckets integer, plan_digests bytea[], plan_sizes integer[])
language sql immutable as $$
  with k as (select search_chunk_buckets(length(p_vector), p_budget) as n),
  lex as (select search_chunk_bucket(l, k.n) as bucket, l from k, unnest(tsvector_to_array(p_vector)) l),
  per as (select lex.bucket, decode(md5(string_agg(lex.l, ' ' order by lex.l collate "C")), 'hex') as digest, count(*)::integer as n
            from lex group by lex.bucket)
  select k.n, array_agg(per.digest order by g), array_agg(coalesce(per.n, 0) order by g)
    from k cross join generate_series(0, k.n - 1) g left join per on per.bucket = g
   group by k.n
$$;

-- Writes the next buckets of the owner's build that no stored chunk holds, whole, while their
-- lexemes stay within p_budget, the first one whatever its size, from the vector the plan read.
create function search_chunk_pass(p_kind text, p_id text, p_budget integer)
returns table (written_buckets integer, written_lexemes integer, remaining_buckets integer)
language sql as $$
  with b as (select * from search_chunk_builds where kind = p_kind and id = p_id),
  todo as (
    select g as bucket, b.digests[g + 1] as digest, b.sizes[g + 1] as n
      from b cross join generate_series(0, b.buckets - 1) g
     where b.sizes[g + 1] > 0
       and not exists (select 1 from search_chunks c
                        where c.kind = p_kind and c.id = p_id and c.project_key = b.project_key
                          and c.buckets = b.buckets and c.bucket = g and c.digest = b.digests[g + 1])),
  take as (
    select t.bucket, t.digest from (
      select todo.bucket, todo.digest, sum(todo.n) over (order by todo.bucket) as running, min(todo.bucket) over () as first_bucket from todo) t
     where t.running <= p_budget or t.bucket = t.first_bucket),
  lex as (
    select search_chunk_bucket(l, b.buckets) as bucket, l
      from b cross join unnest(tsvector_to_array(b.vector)) l),
  ins as (
    insert into search_chunks (kind, id, project_key, buckets, bucket, digest, lexemes)
    select p_kind, p_id, b.project_key, b.buckets, take.bucket, take.digest, array_to_tsvector(array_agg(lex.l))
      from b cross join take join lex on lex.bucket = take.bucket
     group by b.project_key, b.buckets, take.bucket, take.digest
    on conflict do nothing
    returning search_chunks.bucket)
  select (select count(*) from ins)::integer,
         (select coalesce(sum(b.sizes[ins.bucket + 1]), 0) from ins, b)::integer,
         ((select count(*) from todo) - (select count(*) from ins))::integer
$$;

-- Swaps the build in as the owner's state once every non-empty bucket's chunk is stored. A
-- document's state goes to no lower version number and an item's to no lower version, so a swap
-- that lost a race to a later one leaves that one's state. For a document, the lock on its
-- document_search row orders this swap's queue rows (the state trigger's) after any save's that
-- writes that row.
create function search_chunk_swap(p_kind text, p_id text) returns table (swapped boolean, missing integer)
language plpgsql as $$
declare
  b search_chunk_builds;
  m integer;
  n integer;
begin
  select * into b from search_chunk_builds where kind = p_kind and id = p_id for update;
  if not found then
    return query select false, -1;
    return;
  end if;
  if p_kind = 'document' then
    perform 1 from document_search where artifact_id = p_id::uuid for update;
  end if;
  select count(*) into m from generate_series(0, b.buckets - 1) g
   where b.sizes[g + 1] > 0
     and not exists (select 1 from search_chunks c
                      where c.kind = p_kind and c.id = p_id and c.project_key = b.project_key
                        and c.buckets = b.buckets and c.bucket = g and c.digest = b.digests[g + 1]);
  if m > 0 then
    return query select false, m;
    return;
  end if;
  insert into search_chunk_state (kind, id, number, version, created_at, project_key, buckets, digests, vector, swapped_at)
  values (b.kind, b.id, b.number, b.version, b.created_at, b.project_key, b.buckets, b.digests,
          case when b.kind <> 'document' then b.vector end, clock_timestamp())
  on conflict (kind, id) do update
     set number = excluded.number, version = excluded.version, created_at = excluded.created_at,
         project_key = excluded.project_key, buckets = excluded.buckets, digests = excluded.digests,
         vector = excluded.vector, swapped_at = excluded.swapped_at
   where case when excluded.kind = 'document' then excluded.number >= search_chunk_state.number
              else excluded.version >= search_chunk_state.version end;
  get diagnostics n = row_count;
  delete from search_chunks c using search_chunk_state s
   where s.kind = p_kind and s.id = p_id and c.kind = p_kind and c.id = p_id
     and (c.project_key <> s.project_key or c.buckets <> s.buckets or c.digest is distinct from s.digests[c.bucket + 1]);
  delete from search_chunk_builds where kind = p_kind and id = p_id;
  delete from search_chunk_owed where seq = any(b.seen);
  return query select n > 0, 0;
end;
$$;

-- The words a reader reads the chunk GIN by for p_query, and whether the chunks alone decide its
-- match. A query of plain lexemes and one operator, & or |, is exact: an owner matches it exactly
-- when the chunks its state names hold every lexeme, or one of them; its words are its lexemes, or
-- the query itself. Any other query is tested on each candidate's vector. Its words are each lexeme
-- every match holds, with its weight dropped, since a chunk is stripped, and its prefix kept: a
-- lexeme of querytree's query, which reads a negated part as true, with each phrase operator made &,
-- that the query, its marks dropped, does not match without. Where every match holds none, its one
-- word is all its lexemes or-ed. words is null where querytree is T, so no word an index answers
-- narrows the read.
create function search_chunk_words(p_query tsquery, out exact boolean, out words tsquery[])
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
  from search_chunk_state s
  left join artifact_versions v on v.artifact_id = s.artifact_id and v.number = s.number
 where s.kind = 'document'
   and not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)
union all
select d.artifact_id, d.number, d.created_at, d.search
  from document_search d
 where not exists (select 1 from search_chunk_state s where s.kind = 'document' and s.artifact_id = d.artifact_id and s.number >= d.number);

-- old_search is the vector the document was read at before the swap: its old state's version, or its
-- document_search row while that was the one read; null for its first.
create function search_chunk_state_queue() returns trigger language plpgsql as $$
declare
  legacy_number integer;
  old_number integer;
  old_vector tsvector;
begin
  if tg_op = 'DELETE' then
    if old.kind = 'document' then
      insert into search_items_queue (kind, item_id) values ('document', old.artifact_id::text);
    end if;
    return null;
  end if;
  if new.kind <> 'document' then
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
create trigger search_chunk_state_queue after insert or update or delete on search_chunk_state
  for each row execute function search_chunk_state_queue();

create or replace function artifact_versions_document_search() returns trigger language plpgsql as $$
declare
  v_cutover search_chunk_cutover;
begin
  select * into v_cutover from search_chunk_cutover where family = 'document';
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
  insert into search_chunk_owed (kind, id, number, owed_at, next_attempt_at)
  values ('document', new.artifact_id::text, new.number, clock_timestamp(), clock_timestamp());
  return null;
end;
$$;
