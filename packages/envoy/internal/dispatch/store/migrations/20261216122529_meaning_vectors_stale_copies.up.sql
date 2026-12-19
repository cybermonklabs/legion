-- 20261216122529_meaning_vectors_stale_copies.up.sql: deletes the copies an earlier write left
-- unreadable, the last statement of 20261215200438, which this follows.
--
-- The delete reads every row of meaning_vectors: over 1,010,147 synthetic copies it took 21.3 and
-- 21.4 s, 21.1 to 21.2 µs a copy, so about 90 s at the store README's 4.25 million windows, under
-- the runner's 5-minute statement bound. 20261215200438 creates the hiding triggers on issues,
-- artifacts, comments, messages, asks and artifact_deletions, each under SHARE ROW EXCLUSIVE on
-- its table, held to the end of its transaction: run there, the delete held every write to those tables
-- behind it for as long as it ran. Here it runs in a transaction of its own that creates no
-- trigger and alters no table: it takes ROW EXCLUSIVE on meaning_vectors and ACCESS SHARE on the
-- tables meaning_vectors_owner reads, so no read or write of those tables waits for it. A write
-- that deletes one of the stale copies it deletes waits on that copy's row lock until it commits.
--
-- The triggers are in place before it runs, so a write that hides an owner while it runs deletes
-- its owner's copies itself. No search walks a partition before this release's prewarm pass
-- records it (meaning_vectors_residency). The deleted copies' graph entries stay dead until the
-- index upkeep rebuilds the graph, as every delete's do: each was a copy the partition's readers
-- could read when the graph took it in, or one an earlier release's repair already queued.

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
