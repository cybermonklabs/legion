-- 20261209161923 sets one storage option on document_search_vector. It reads no row, writes no
-- row and refuses none: the index holds the same entries after it, and later writes put theirs
-- into the index itself rather than into a list in front of it, so search answers what it
-- answered before. There is nothing for a census to count, so it counts nothing. What the
-- pre-deploy report should be read for here is the holders of document_search's locks: the alter
-- takes ACCESS EXCLUSIVE on the index for the instant it writes one catalog row.
select 0;
