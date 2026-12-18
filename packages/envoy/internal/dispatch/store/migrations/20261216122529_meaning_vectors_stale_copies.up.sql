-- 20261216122529_meaning_vectors_stale_copies.up.sql: deletes the copies an earlier write left
-- unreadable and starts dirty every named partition that has a graph, the last two statements of
-- 20261215200438, which this follows.
--
-- The delete reads every row of meaning_vectors: over 1,010,147 synthetic copies it took 21.3 and
-- 21.4 s, 21.1 to 21.2 µs a copy, so about 90 s at the store README's 4.25 million windows, under
-- the runner's 5-minute statement bound. 20261215200438 creates the hiding triggers on issues,
-- artifacts, comments, messages, asks and artifact_deletions, each under SHARE ROW EXCLUSIVE on
-- its table, held to the end of its transaction: run there, the delete held every write to those tables
-- behind it for as long as it ran. Here it runs in a transaction of its own that creates no
-- trigger and alters no table: it takes ROW EXCLUSIVE on meaning_vectors and meaning_vectors_dirty
-- and ACCESS SHARE on the tables meaning_vectors_owner reads, so no read or write of those tables
-- waits for it. A write that deletes one of the stale copies it deletes waits on that copy's row
-- lock until it commits.
--
-- The triggers are in place before it runs, so a write that hides an owner while it runs marks its
-- own partition dirty and queues its own repair. No search walks a partition before this release's
-- prewarm pass records it (meaning_vectors_residency), and the rows this migration writes keep
-- each partition that has a graph out of search until a horizon for its graph passes them.

-- The copies an earlier write left unreadable: every copy whose owner is not, as it is now, of the
-- partition's project.
delete from public.meaning_vectors v
 where not exists (
   select 1 from public.embeddings e
    cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
    where e.kind = v.kind and e.id = v.id
      and e.embedding is not null and e.model is not null
      and o.project_key = v.project_key
 );

-- Every named partition that has a graph starts dirty, under this migration's xid, with no count
-- (copies null): a graph built before it may hold the dead entries of copies deleted before it, by
-- the delete above or by an earlier repair of a hidden owner, which no dirty row covers and nothing
-- counted. A null count keeps the partition out of search however few copies the other rows count
-- (store.ReadMeaningVectorIndexes) until a horizon for its graph reaches the row's mark. A partition
-- with no graph gets no row: its first graph is built after this delete has committed, and indexes
-- only rows live then, so it holds no entry of a copy deleted here or before (store's first-build
-- horizon, meaning_vectors_graph_builds). A graph whose build is still running, or failed and left
-- invalid, counts as one: a build that began before this delete indexes the copies it deletes.
insert into public.meaning_vectors_dirty (project_key)
select p.key
  from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
 where h.inhparent = 'public.meaning_vectors'::regclass
   and exists (select from pg_class x join pg_index i on i.indexrelid = x.oid and i.indrelid = c.oid
                where x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw');
