-- 0056_search_text.up.sql
-- replaces: 0056_search_text.up.sql sha256:30123d526269593ec34dedcbb29caeee96bfd46f32f3755848d96509bb689f20
-- replaces: 0056_search_text.up.sql sha256:270e75bc8598801568c6425695b0c413e47224e9701f2433b1e6c924a0fd246a
-- replaces: 0056_search_text.up.sql sha256:5cc406918044f84e1c8f529f37a9554661c80956857abae211f9650233e4632a
-- Search indexing in time linear in the text (LEGION-465), part 1 of 7: the normaliser.
--
-- Postgres's text-search parser tries to read a host name wherever letters or digits meet an
-- underscore, and gives up only at the end of the whitespace-free run it is in, so a run such as
-- `a_a_a_…` is scanned again from every letter in it: to_tsvector took 5 s at 25 KB, 21 s at 50 KB
-- and 84 s at 100 KB of `a_` (Postgres 16.15; src/backend/tsearch/wparser_def.c, TPS_InHost).
-- search_text breaks such a run with a space after every sixteenth underscore-joined segment,
-- which bounds the rescans; a word run split at an underscore gives the same lexemes, since the
-- parser reads `_` between words as a blank. Of 3,336 real documents (the repository's markdown
-- and every production document), none changes its vector.
--
-- 0057-0061 give each table's search column to a trigger that applies it, one table per migration
-- so one transaction holds one table's ACCESS EXCLUSIVE lock, for the milliseconds its catalog
-- change takes; 0062 re-indexes the rows whose vector it could change. The function is STRICT, as
-- to_tsvector, setweight and regexp_replace in the expressions it joins are; ask_search_suffix,
-- which the asks expression also calls, is not.
--
-- The per-table lock covers only `DROP EXPRESSION` and trigger setup.
-- `0062` re-indexes only rows with runs of sixteen or more underscore-joined segments, under `ROW
-- EXCLUSIVE`. Neither the function nor trigger migrations `0056`–`0061` refuse or rewrite a row.
-- `0062` rewrites every regex-matching candidate to recompute its vector, even if the vector stays the same.
create function search_text(body text) returns text
language sql immutable parallel safe strict as $$
  select regexp_replace(body, '((?:[A-Za-z0-9.-]+_){16})', '\1 ', 'g')
$$;
