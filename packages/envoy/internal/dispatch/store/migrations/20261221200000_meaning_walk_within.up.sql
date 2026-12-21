-- 20261221200000_meaning_walk_within.up.sql
--
-- meaning_walk_within(walk, deadline, left_ms) is the gate of a meaning walk's calls of its HNSW
-- index (api.searchMeaningCandidates): true while more than left_ms is left to deadline, the end of
-- the walk's transaction (api.searchWalkDeadline), and past it the statement ends as a statement
-- timeout ends one (SQLSTATE 57014, query_canceled), which every caller of a meaning statement
-- already answers as its bound running out.
--
-- pgvector makes a walk's first call, and each call that resumes it under hnsw.iterative_scan, as
-- one call that checks for no cancel, so a statement timeout or a cancel that lands inside one waits
-- for it to end. A walk tests this gate once before its first call and again on every row its scan
-- hands up, the last of which comes before the call that resumes it, so no call starts once the time
-- left to its transaction's end is less than that call's bound.
--
-- The caller reads the deadline: a transaction that names no end of its own is held to the server's
-- 5 s from its start, so an operator's EXPLAIN ANALYZE of a meaning statement sets a
-- transaction_timeout as long as it needs.
--
-- walk is what the error names: the walk's candidates where the gate comes before its first call,
-- and the row's own embeddings.kind where it tests a row. That column places the test at the scan of
-- embeddings, on each row the index hands up, and not above a join that only some rows reach. The
-- function's cost is below any operator's, so the scan tests it before every other filter, and a row
-- another project's filter refuses is still tested. The walk tests it as `is not null`, which the
-- planner reckons keeps 99.5% of rows, where it would reckon a third for a bare call. It sets nothing
-- and writes nothing, so it is parallel safe, and a worker reads its leader's transaction start.
--
-- `create function` takes no lock on any table, and only the build that ships with it calls it.
create function public.meaning_walk_within(walk text, deadline timestamptz, left_ms integer)
returns boolean
language plpgsql volatile parallel safe cost 0.0001
as $$
begin
  if pg_catalog.clock_timestamp() + left_ms * interval '1 millisecond' < deadline then
    return true;
  end if;
  raise exception 'meaning walk % reached its gate % ms into its transaction', walk,
    pg_catalog.round(extract(epoch from deadline - pg_catalog.transaction_timestamp()) * 1000) - left_ms
    using errcode = 'query_canceled';
end
$$;
