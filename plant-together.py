"""plant-together.py <list> <folder> db=: plants words that stand TOGETHER in many documents, like the words of a template, into z_places.words_filled and z_places.documents_made. Four groups of six words, zqk921x1 to zqk924x6, together in 2, 5, 10 and 20 of 100 documents; each word stands in a few more documents by itself. In nine of ten of these documents the first two stand side by side. Nothing else changes. Then it compares the rows with the documents. Done once; a second run only compares."""
import os, subprocess, sys, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db']))
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True)
    if g.returncode: print('PROVES NOTHING: a statement failed:', g.stderr[:400], flush=True); sys.exit(2)
    return g.stdout.strip()
UNIT = 1048576; GROUPS = {921: (.02, .06), 922: (.05, .08), 923: (.10, .11), 924: (.20, .21)}; t = time.time()
if psql("select count(*) from z_places.made where i between 921 and 924") == '0':
    if psql("select count(*) from z_places.words_filled where word like 'zqk921x%'") != '0': print('PROVES NOTHING: a run was cut off half way'); sys.exit(2)
    put = ', '.join(f"({i}, {j}, 'zqk{i}x{j}', {round(a * UNIT)}, {round(a * UNIT)}, {round((b - a) / (1 - a) * UNIT)}, {round(.9 * a * UNIT)}, true)" for i, (a, b) in GROUPS.items() for j in range(1, 7)); donors = int(psql('select count(*) from z_places.donors')); H = lambda s: f'(hashint8extended(d.no, {s}) & {UNIT - 1})'
    psql(f"""set max_parallel_workers_per_gather = 8; set parallel_setup_cost = 0; set parallel_tuple_cost = 0; set min_parallel_table_scan_size = 0; set work_mem = '1GB'; drop table if exists z_places.together_rows, z_places.documents_next, z_places.together_made;
create table z_places.together_made (like z_places.made); insert into z_places.together_made values {put}; analyze z_places.together_made;
create table z_places.together_rows as select y.no, y.word, case when y.j = 2 and y.x < y.upto then (select coalesce(nullif(array(select distinct g from (select g from unnest(o.places) g where g - 1 <> all (f.places) union all select f.places[1] + 1 where y.x < y.matched) u(g) order by g), '{{}}'), array[16300])) else o.places end as places
  from (select d.no, m.*, {H('m.i * 1000')} as x, {H('m.i * 1000 + m.j')} as own from (select words_no::bigint as no from z_places.documents_made where pg_column_size(search) < 400000) d cross join z_places.together_made m) y
  join z_places.donors o on o.id = (hashint8extended(y.no, y.i * 1000 + y.j + 500) & 1048575) % {donors} join z_places.donors f on f.id = (hashint8extended(y.no, y.i * 1000 + 501) & 1048575) % {donors}
 where y.x < y.upto or (y.x >= y.low and y.own < y.p);
create table z_places.documents_next (like z_places.documents_made including defaults including storage including generated);""")
    print(f"ROWS made in {time.time() - t:.0f} s: {psql('select count(*) from z_places.together_rows')}", flush=True)
    cols = psql("select string_agg(quote_ident(attname), ', ' order by attnum) from pg_attribute where attrelid = 'z_places.documents_made'::regclass and attnum > 0 and not attisdropped and attgenerated = ''")
    psql(f"""set max_parallel_workers_per_gather = 8; set work_mem = '1GB'; set maintenance_work_mem = '4GB'; set max_parallel_maintenance_workers = 8;
insert into z_places.documents_next ({cols}) select {', '.join('case when m.more is null then d.search else (d.search::text || m.more)::tsvector end' if c == 'search' else 'd.' + c for c in cols.split(', '))} from z_places.documents_made d left join (select no, string_agg(' ' || word || ':' || array_to_string(places, ','), '') as more from z_places.together_rows group by no) m on m.no = d.words_no order by d.words_no;
alter table z_places.documents_next add constraint documents_next_pkey primary key (artifact_id); create index documents_next_words on z_places.documents_next using gin (search);""")
    print(f'THE DOCUMENTS stand anew after {time.time() - t:.0f} s', flush=True)
    psql("""begin; insert into z_places.words_filled (word, no, places) select r.word, r.no::int, array_to_string(r.places[s:s + 63], ',') from z_places.together_rows r cross join lateral generate_series(1, array_length(r.places, 1), 64) s order by r.no, r.word, s;
drop table z_places.documents_made; alter table z_places.documents_next rename to documents_made; alter index z_places.documents_next_pkey rename to documents_made_pkey; alter index z_places.documents_next_words rename to documents_made_words; insert into z_places.made select * from z_places.together_made; drop table z_places.together_made, z_places.together_rows; commit;""")
    psql('vacuum (analyze) z_places.words_filled;'); psql('vacuum (analyze) z_places.documents_made;'); print(f'PLANTED in {time.time() - t:.0f} s', flush=True)
n = int(psql('select count(*) from z_places.documents_made'))
for i in GROUPS:
    w = [f'zqk{i}x{j}' for j in range(1, 7)]; c = lambda x: int(psql(f"select count(*) from z_places.documents_made where search @@ '{x}'::tsquery")); five, six, side = c(' & '.join(w[:5])), c(' & '.join(w)), c(' & '.join([f'{w[0]} <-> {w[1]}', *w[2:]]))
    print(f"GROUP {i}: of {n} documents five together in {five} ({100 * five / n:.1f} of 100), six in {six}, two of them side by side in {side}, the single words in {' '.join(str(round(100 * c(x) / n, 1)) for x in w)} of 100", flush=True)
CHECK = lambda broken='': psql(f"""with s as (select words_no as no, search from z_places.documents_made where words_no % 97 = 5), h as (select w.no, count(*) as n, sum(hashtextextended(w.word || chr(1) || w.places{broken}, 7377)::numeric) as s from z_places.words_filled w where w.no % 97 = 5 and w.word >= 'zqk92' and w.word < 'zqk93' and w.word like 'zqk92_x%' group by w.no),
 v as (select s.no, count(*) as n, sum(hashtextextended(u.lexeme || chr(1) || array_to_string(u.positions[g:g + 63], ','), 7377)::numeric) as s from s cross join lateral unnest(s.search) u cross join lateral generate_series(1, array_length(u.positions, 1), 64) g where u.lexeme like 'zqk92_x%' group by s.no)
 select count(*) filter (where h.s is distinct from v.s or h.n is distinct from v.n), count(*) from h full join v using (no);""").split('\t')
a, b = CHECK(), CHECK(" || case when w.no % 9 = 0 and w.word like '%x3' then ' ' else '' end"); print(f'THE ROWS and the documents: differ {a[0]} of {a[1]} looked at | CONTROL, places changed: differ {b[0]}', flush=True); sys.exit(2 if a[0] != '0' or a[1] == '0' or b[0] == '0' else 0)
