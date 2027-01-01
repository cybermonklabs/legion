-- No row of a word is missing and none is too many, after the writes: each document's rows are counted beside the words of its text as it stands. A word has one row for each 64 places.
with h as (select no, count(*) as n from z_places.document_words group by no),
 w as (select d.words_no as no, sum(greatest(1, ceil(coalesce(array_length(u.positions, 1), 0) / 64.0))) as n from z_places.documents d cross join lateral unnest(d.search) u group by 1)
select 'DOCUMENTS whose rows of words are not those of their text: ' || count(*) filter (where h.n is distinct from w.n) || ' of ' || count(*) || ' | rows held ' || sum(h.n) || ', rows wanted ' || sum(w.n) as whole from h full join w using (no);
