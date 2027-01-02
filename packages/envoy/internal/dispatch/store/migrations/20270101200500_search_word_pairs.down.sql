-- Run the down file of 20270101200501 first: its index depends on this function. Then end every process of a build that
-- holds this migration, because a search for a phrase asks the function for its pairs.
drop function if exists public.search_word_pairs(tsvector);
