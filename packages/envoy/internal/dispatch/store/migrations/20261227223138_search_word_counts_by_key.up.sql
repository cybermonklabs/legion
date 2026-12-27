-- 20261227223138_search_word_counts_by_key.up.sql — search_word_counts_add (20261219040000) reads
-- the count of each word that a statement changes by the table's primary key, whatever the
-- statistics say.
--
-- Why it exists. The function runs under the search items lock, which every write of search_items
-- waits for, and two of its statements join the changed words to search_word_counts: the check for
-- a count below zero and the word MERGE. The planner chose each join from the table's statistics
-- and from its guess of how many words change, and two of its choices read far more than the
-- changed words' counts:
--
--   - A change of tens of thousands of words, as a new version of a 1 MiB log makes, joined them to
--     a hash of the whole table, which each of the two statements read in full. A session plans its
--     first five calls for their values, so each new connection could do it.
--   - A session's later calls run a plan made for about ten words. Made while the statistics said
--     the table was almost empty, as an analyze after most of its words went leaves them, that plan
--     compared each changed word with every word of the table, and the session kept it for the next
--     change of tens of thousands of words.
--
-- With the four settings below, which hold inside this function alone, both statements probe the
-- primary key once for each changed word. Each setting is needed: without the hash and merge joins
-- alone, the planner scans the table inside the loop; without the scan too, it keeps the rows of one
-- whole read of the index and compares each word with them all.
--
-- What it locks: the function's row of pg_proc, and no table. A session takes the settings at its
-- next call. The bodies are unchanged, so the release before this one runs the function as this one
-- does, and a rollback past this release needs no statement; the .down.sql takes the settings off.
alter function public.search_word_counts_add(text[], tsvector[], integer[])
  set enable_seqscan = off
  set enable_hashjoin = off
  set enable_mergejoin = off
  set enable_material = off;
