"""words-fill.py <list> <folder> db= [docs=<1000 numbers at a time>] [most=<minutes, 75>]: the table of words as the first fill of production makes it: an empty table with its index, then one document after another in the order of their numbers, by one process. z_places.document_words was built the other way round: rows first, index after. Same rows; what differs is how full the pages of the index are.
It prints the size of the index on the way, the log, and both tables' sizes. It ends 1 if the rows are not the same number or the time is up."""
import os, sys, subprocess, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); began = time.time(); MOST = float(opt.get('most', 75)) * 60; STEP = int(opt.get('docs', 1000))
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True)
    if g.returncode: print('REFUSED', g.stderr[:300], flush=True); sys.exit(1)
    return g.stdout.strip()
psql("""drop table if exists z_places.words_filled; create table z_places.words_filled (word text collate "C" not null, no integer not null, places text not null) with (autovacuum_vacuum_scale_factor = 0.01, autovacuum_vacuum_insert_scale_factor = 0.01, autovacuum_enabled = off);
create index words_filled_word on z_places.words_filled (word, no) include (places);""")
last = int(psql('select max(words_no) from z_places.documents')); docs = int(psql('select count(*) from z_places.documents where search is not null')); l0 = psql('select pg_current_wal_insert_lsn()'); done = 0; said = time.time()
print(f'FILL: {docs} documents, {STEP} numbers in one transaction, largest number {last}', flush=True)
for a in range(1, last + 1, STEP):
    if time.time() - began > MOST: print(f'THE TIME IS UP at number {a} of {last}', flush=True); sys.exit(1)
    psql(f"""set max_parallel_workers_per_gather = 0; insert into z_places.words_filled (word, no, places)
select u.lexeme, d.words_no, case when u.positions is null then '' when 'D' = all (u.weights) then array_to_string(u.positions[s:s + 63], ',') else (select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n) from unnest(u.positions[s:s + 63], u.weights[s:s + 63]) with ordinality p(at, weight, n)) end
  from (select words_no, search from z_places.documents where words_no between {a} and {a + STEP - 1} and search is not null order by words_no) d cross join lateral unnest(d.search) u cross join lateral generate_series(1, coalesce(array_length(u.positions, 1), 1), 64) s;""")
    if time.time() - said > 120 or a + STEP > last: said = time.time(); print('  FILLED up to number', min(a + STEP - 1, last), 'of', last, '|', psql("select round(pg_relation_size('z_places.words_filled') / 1048576.0) || ' MB table, ' || round(pg_relation_size('z_places.words_filled_word') / 1048576.0) || ' MB index'"), f'| {(time.time() - began) / 60:.1f} minutes', flush=True)
took = time.time() - began; log_ = float(psql(f"select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '{l0}')")); print(f'FILLED in {took / 60:.1f} minutes, {took / docs * 1000:.1f} ms and {log_ / docs / 1024:.0f} kB of log a document, {log_ / 2**30:.1f} GB of log in all', flush=True)
t = time.time(); psql('vacuum (analyze) z_places.words_filled'); print(f'VACUUM of the filled table {time.time() - t:.0f} s', flush=True)
t = time.time(); psql("set maintenance_work_mem = '2GB'; reindex table z_places.document_words; vacuum (analyze) z_places.document_words;"); print(f'THE OTHER INDEX BUILT AGAIN, with a vacuum, {time.time() - t:.0f} s', flush=True)
n = [int(x) for x in psql("select (select count(*) from z_places.words_filled), (select count(*) from z_places.document_words)").split('\t')]; sizes = [int(x) for x in psql("select pg_relation_size('z_places.words_filled_word'), pg_indexes_size('z_places.document_words'), pg_relation_size('z_places.words_filled'), pg_relation_size('z_places.document_words')").split('\t')]
print(f'THE INDEX: filled {sizes[0] / 1048576:.0f} MB, built {sizes[1] / 1048576:.0f} MB, filled over built {sizes[0] / sizes[1]:.3f} | table: filled {sizes[2] / 1048576:.0f} MB, other {sizes[3] / 1048576:.0f} MB | rows {n[0]} and {n[1]}', flush=True)
sys.exit(0 if n[0] == n[1] else 1)
