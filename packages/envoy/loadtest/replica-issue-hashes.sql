-- Gives the replicas' issue rows of public.embeddings the hash of their own text, on a copy that
-- loadgen copy multiplied, before a Dispatch first starts on it:
--
--   psql -X -v ON_ERROR_STOP=1 -f replica-issue-hashes.sql
--
-- A replica's text names the replica's own keys, addresses and ids where its source's names the
-- source's, but its row holds its source's hashes. The server compares content_hash with the hash
-- of the issue's present text, so it would make a new vector of each such replica.
--
-- A replica is mended where its source holds the vector of its own present text; it keeps its
-- vector. A replica whose source owes a vector owes one too, and is left as it is. Beside the two
-- hashes, text_snapshot takes the text they are of. The statement names no other column, so no
-- trigger of embedding, model, kind, id or project_key fires, and meaning_vectors stays as it is.
-- The triggers of every update of embeddings write the issue's coverage state, and the count of
-- the writes to embeddings where a server has installed it.
--
-- It runs on a copy that stopped after its last replica and before its index builds, and on a
-- finished one. The first is the cheaper: content_hash and embedded_hash stand in the predicates of
-- indexes of embeddings, so each mended row enters every index that holds it again, and in the
-- first state the HNSW indexes are not there. It is one transaction, so a run that is refused or cut
-- off leaves no row changed, and a second run mends nothing.
--
-- It refuses a copy whose replicas it cannot pair with their sources: one with a project whose
-- counter is no multiple of the copy's, with a replica missing, with an issue that is neither a
-- source nor a replica, or with a replica's row that holds neither its source's hashes nor its own.
-- The multiply gives every project's issues replicas, so an issue without one was written later.
-- It refuses a copy that has not turned its triggers on again too: its replicas may not all be there,
-- and the triggers would not write the mended rows' coverage state.
--
-- The answer is one row: the replicas mended, the source's issues whose vector is of their present
-- text (sources_current), and those that owe a vector, which their replicas owe too (sources_owing).
begin;
set local work_mem = '256MB';

-- Each check stops at its first five rows, so PostgreSQL may search one list for every row of the
-- other. Both lists have an index on source, which keeps that search short.
create temporary table replica_issues (source text not null, replica text primary key) on commit drop;

-- The multiply drops its key map as it ends. Then each project's counter stands above as many equal
-- spans of numbers as the copy has multiples, and the first span is the source's.
do $$
declare
  copies integer;
  wrong text;
begin
  select (record->>'multiple')::integer into strict copies from public.loadtest_copy_progress where step = 'census';
  if copies = 1 then
    return;
  end if;
  if not exists (select from public.loadtest_copy_progress where step = 'resume triggers') then
    raise exception 'the copy has not turned its triggers on again since it began to write replicas; no row changed';
  end if;
  if to_regclass('loadtest_copy.issue_map') is not null then
    insert into replica_issues select old_key, new_key from loadtest_copy.issue_map;
  else
    select string_agg(key, ', ' order by key) into wrong from public.projects where (next_number - 1) % copies <> 0;
    if wrong is not null then
      raise exception 'the issue counter of % does not stand at a multiple of the copy''s %: it moved after the multiply, so no replica was paired and no row changed', wrong, copies;
    end if;
    insert into replica_issues
    select source.key, source.project_key || '-' || (source.number + r * project.span)
    from (select key, (next_number - 1) / copies as span from public.projects) project
    join public.issues source on source.project_key = project.key and source.number <= project.span
    cross join generate_series(1, copies - 1) r;
  end if;
  create index on replica_issues (source);
  analyze replica_issues;
  select string_agg(key, ', ') into wrong from (
    select replica as key from replica_issues where not exists (select from public.issues i where i.key = replica)
    union all
    select key from public.issues i where not exists (select from replica_issues where source = i.key)
      and not exists (select from replica_issues where replica = i.key)
    order by key limit 5
  ) unpaired;
  if wrong is not null then
    raise exception 'the copy''s issues do not pair as sources and replicas, at % first: a replica is not written, or an issue was written after the multiply; no row changed', wrong;
  end if;
end $$;

create temporary table source_issues on commit drop as
select i.key as source, e.content_hash, e.embedded_hash,
       coalesce(e.embedding is not null and not e.dead and e.embedded_hash = e.content_hash
         and e.content_hash = encode(sha256(convert_to(
           public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)), 'UTF8')), 'hex'), false) as current
from public.issues i
left join public.embeddings e on e.kind = 'issue' and e.id = i.key
where exists (select from replica_issues r where r.source = i.key);
alter table source_issues add primary key (source);
analyze source_issues;

do $$
declare
  wrong text;
begin
  select string_agg(replica, ', ') into wrong from (
    select r.replica
    from replica_issues r
    join source_issues s using (source)
    join public.issues i on i.key = r.replica
    left join public.embeddings e on e.kind = 'issue' and e.id = r.replica
    where (e.content_hash, e.embedded_hash) is distinct from (s.content_hash, s.embedded_hash)
      and e.content_hash is distinct from encode(sha256(convert_to(
        public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)), 'UTF8')), 'hex')
    order by r.replica limit 5
  ) other;
  if wrong is not null then
    raise exception 'replicas hold neither their source''s hashes nor their own, % first: a server wrote them after the multiply; no row changed', wrong;
  end if;
end $$;

with mended as (
  update public.embeddings e
  set text_snapshot = own.text, content_hash = own.hash, embedded_hash = own.hash
  from source_issues s
  join replica_issues r using (source)
  join public.issues i on i.key = r.replica
  cross join lateral (
    select t.text, encode(sha256(convert_to(t.text, 'UTF8')), 'hex') as hash
    from (select public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)) as text offset 0) t
    offset 0
  ) own
  where s.current and e.kind = 'issue' and e.id = r.replica and e.embedding is not null and not e.dead
    and e.content_hash = s.content_hash and e.embedded_hash = s.content_hash and own.hash <> s.content_hash
  returning e.id
)
select (select count(*) from mended) as mended,
       (select count(*) from source_issues where current) as sources_current,
       (select count(*) from source_issues where not current) as sources_owing;
commit;
