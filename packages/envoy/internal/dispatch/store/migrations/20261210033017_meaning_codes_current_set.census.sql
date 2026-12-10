-- The migration inserts the one registry row of the current set into meaning_codes_sets, which
-- 20261210033016 created empty, and reads at most one row of embeddings: nothing can refuse or
-- be rewritten.
select 0;
