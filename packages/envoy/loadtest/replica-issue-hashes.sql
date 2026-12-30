-- Gives the replicas' issue rows of public.embeddings the hash of their own text, on a copy that
-- loadgen copy multiplied, before a Dispatch with an embedder first starts on it:
--
--   psql -X -v ON_ERROR_STOP=1 -f replica-issue-hashes.sql
--
-- A replica's text names the replica's own keys, addresses and ids where its source's names the
-- source's, but its row holds its source's hashes. The server compares content_hash with the hash
-- of the issue's present text, so it would make a new vector of each such replica.
--
-- A replica is mended where its source holds the vector of its own present text; it keeps its
-- vector. A replica whose source owes a vector owes one too, and is left as it is. Beside the two
-- hashes, text_snapshot takes the text they are of. No other column or table changes, but for the
-- rows that the statement's triggers write: the issue's coverage state, and the count of writes to
-- embeddings.
--
-- It runs on a finished copy, and on one that stopped after its last replica and before its index
-- builds. The second state is the cheaper one: each mended row gets a new version, which every
-- index of embeddings takes, and in that state the copy has no HNSW index on it. A second run mends
-- nothing. It is one transaction, so a run that is cut off leaves no row changed.
--
-- The answer is one row:
--   mended            replicas given the hash of their own text
--   unlike_source     replicas of current sources that hold neither their source's hash nor their
--                     own, left as they are: 0 unless a server wrote them after the multiply
--   sources_current   issues of the source whose vector is of their present text
--   sources_owing     the source's other issues, which the server embeds, as it does their replicas
begin;
set local work_mem = '256MB';

create temporary table replica_issues (replica text primary key, source text not null) on commit drop;

-- The multiply drops its key map as it ends. Then a project's source numbers are the first of the
-- multiple equal spans that its counter stands above.
do $$
declare
  copies integer;
begin
  if to_regclass('loadtest_copy.issue_map') is not null then
    insert into replica_issues select new_key, old_key from loadtest_copy.issue_map;
    return;
  end if;
  select (record->>'multiple')::integer into strict copies from public.loadtest_copy_progress where step = 'census';
  insert into replica_issues
  select replica.key, source.key
  from (select key, (next_number - 1) / copies as span from public.projects) project
  join public.issues replica on replica.project_key = project.key
    and replica.number > project.span and replica.number <= project.span * copies
  join public.issues source on source.project_key = project.key
    and source.number = (replica.number - 1) % project.span + 1
  where project.span > 0;
end $$;
analyze replica_issues;

create temporary table source_issues on commit drop as
select e.id as source, e.content_hash,
       e.embedding is not null and not e.dead and e.embedded_hash is not distinct from e.content_hash
         and e.content_hash = encode(sha256(convert_to(
           public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)), 'UTF8')), 'hex') as current
from public.embeddings e
join public.issues i on i.key = e.id
where e.kind = 'issue' and exists (select from replica_issues r where r.source = e.id);
analyze source_issues;

with mended as (
  update public.embeddings e
  set text_snapshot = own.text, content_hash = own.hash, embedded_hash = own.hash
  from source_issues s
  join replica_issues r on r.source = s.source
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
       (select count(*)
        from source_issues s
        join replica_issues r on r.source = s.source
        join public.embeddings e on e.kind = 'issue' and e.id = r.replica
        join public.issues i on i.key = r.replica
        where s.current and (e.content_hash <> s.content_hash or e.embedded_hash is distinct from e.content_hash)
          and (e.embedded_hash is distinct from e.content_hash or e.content_hash <> encode(sha256(convert_to(
            public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)), 'UTF8')), 'hex'))) as unlike_source,
       (select count(*) from source_issues where current) as sources_current,
       (select count(*) from source_issues where not current) as sources_owing;
commit;
