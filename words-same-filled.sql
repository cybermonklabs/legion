-- words-same-filled.sql: every row of a word holds exactly the places of its document's text. For each document the rows are summed up as (how many, sum of a hash of word and places) and compared with the same sum made from its word list. words-whole.sql counts the rows only.
-- CONTROL first: among the documents with the numbers up to 300, one place of one row is changed inside a transaction that is rolled back; the same comparison has to find one document there, and none before.
\set ON_ERROR_STOP on
set max_parallel_workers_per_gather = 8; set parallel_setup_cost = 0; set parallel_tuple_cost = 0; set min_parallel_table_scan_size = 0; set work_mem = '1GB'; set jit = off;
create or replace function z_places.rows_differ(upto int) returns table (differ bigint, documents bigint, held numeric, wanted numeric) language sql stable as $$
 with h as (select no, count(*) as n, sum(hashtextextended(word || chr(1) || places, 7377)::numeric) as s from z_places.words_filled where no <= upto group by no),
 w as (select d.words_no as no, count(*) as n, sum(hashtextextended(u.lexeme || chr(1) || case when u.positions is null then '' when 'D' = all (u.weights) then array_to_string(u.positions[g:g + 63], ',')
   else (select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n) from unnest(u.positions[g:g + 63], u.weights[g:g + 63]) with ordinality p(at, weight, n)) end, 7377)::numeric) as s
   from z_places.documents_filled d cross join lateral unnest(d.search) u cross join lateral generate_series(1, coalesce(array_length(u.positions, 1), 1), 64) g where d.words_no <= upto group by 1)
 select count(*) filter (where h.n is distinct from w.n or h.s is distinct from w.s), count(*), sum(h.n), sum(w.n) from h full join w using (no) $$;
select 'CONTROL, before the change' as what, differ, 'of', documents from z_places.rows_differ(300);
begin;
update z_places.words_filled set places = places || ',16382' where ctid = (select ctid from z_places.words_filled where no = (select min(words_no) from z_places.documents_filled) and places <> '' order by word collate "C" limit 1);
select 'CONTROL, one place changed' as what, differ, 'of', documents, case when differ = 1 then 'found' else 'NOT FOUND: PROVES NOTHING' end from z_places.rows_differ(300);
rollback;
select 'FILLED TABLE, DOCUMENTS whose words or places are not those of their text: ' || differ || ' of ' || documents || ' | rows held ' || held || ', rows wanted ' || wanted as same from z_places.rows_differ(2147483647);
