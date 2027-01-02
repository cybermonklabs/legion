"""words-longest.py <not read> <out dir> db=<database> [made=20000,80000] [limit=600]: how long one statement takes that writes, or removes, all rows of one document with very many different words, from emptied memory. Each is taken back. It changes no document.
The documents: the three true ones with the most different words, the largest of the artificial ones, made lists of words that no document has, of made=<different words>, and lists of words that documents have, of true=<different words>; a list of words can hold 1 MB, so about 80,000 words of eight letters are near the most there can be."""
import json, os, re, subprocess, sys
opt = dict(x.split('=', 1) for x in sys.argv[3:]); dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']; HERE = os.path.dirname(os.path.abspath(__file__)); LIMIT = int(opt.get('limit', 600)); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
def stop(text): print('PROVES NOTHING:', text); sys.exit(2)
def psql(text, may=False):
    r = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=terse'], input=text, capture_output=True, text=True)
    if r.returncode:
        if may: return None
        stop('a statement failed: ' + re.sub(r"'[^']{24,}'", "'…'", r.stderr)[:200])
    return r.stdout.strip()
if psql("select to_regprocedure('z_places.put_rows(int, tsvector)') is null or to_regprocedure('z_places.take_rows(int, tsvector)') is null") == 't': psql(re.search(r'PROCEDURES = r"""(.*?)"""', open(os.path.join(HERE, 'words-step3.py')).read(), re.S).group(1))
evict = psql("select p.oid::regproc from pg_proc p where p.proname = 'pg_buffercache_evict_all'")
if not evict: stop('nothing here can empty the memory')
print('SETTINGS', psql("select string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('shared_buffers', 'debug_io_direct', 'full_page_writes', 'wal_compression', 'autovacuum', 'server_version')"), flush=True)
print('DIFFERENT WORDS OF A DOCUMENT:', psql("set max_parallel_workers_per_gather = 8; select 'middle ' || percentile_disc(0.5) within group (order by n) || ', 95 of 100 ' || percentile_disc(0.95) within group (order by n) || ', 999 of 1,000 ' || percentile_disc(0.999) within group (order by n) || ', most ' || max(n) || ' | documents with more than 10,000: ' || count(*) filter (where n > 10000) || ', more than 20,000: ' || count(*) filter (where n > 20000) || ', of ' || count(*) from (select length(d.search) as n from z_places.documents d join public.artifacts a on a.id = d.artifact_id where a.slug not like 'z-large-%' and d.search is not null) x"), flush=True)
pick = lambda how, many: [l.split('\t') for l in psql(f"select d.artifact_id, length(d.search), d.words_no from z_places.documents d join public.artifacts a on a.id = d.artifact_id where a.slug {how} 'z-large-%' and d.search is not null and d.words_version = d.number order by 2 desc, 1 limit {many}").splitlines()]
todo = [(f'true document {i + 1}', x[1], f"(select search from z_places.documents where artifact_id = '{x[0]}')", x[2]) for i, x in enumerate(pick('not like', 3))] + [('the largest artificial one', x[1], f"(select search from z_places.documents where artifact_id = '{x[0]}')", x[2]) for x in pick('like', 1)]
psql("drop table if exists z_places.made_lists; create table z_places.made_lists (n int, search tsvector);")
for n in [int(x) for x in opt.get('made', '20000,80000').split(',')]:
    if psql(f"insert into z_places.made_lists select {n}, string_agg('''' || w || ''':' || least(i, 16383), ' ')::tsvector from (select substr(md5('z' || i), 1, 8) as w, i from generate_series(1, {n}) i) x", True) is None: print(f'A list of {n:,} words does not fit'); continue
    todo.append((f'a made list of {n:,} new words', psql(f'select length(search) from z_places.made_lists where n = {n}'), f'(select search from z_places.made_lists where n = {n})', None))
for n in [int(x) for x in opt.get('true', '20000,80000').split(',')]:  # words that documents have, so that each row lies somewhere else in the index
    if psql(f"insert into z_places.made_lists select -{n}, string_agg('''' || replace(replace(w, '\\', '\\\\'), '''', '''''') || ''':1', ' ')::tsvector from (select w from (select distinct u.lexeme as w from (select search from z_places.documents where search is not null order by md5(artifact_id::text || 'true') limit {opt.get('from', '6000')}) d cross join lateral unnest(d.search) u where octet_length(u.lexeme) between 2 and 40) y order by md5(w) limit {n}) x", True) is None: print(f'A list of {n:,} true words does not fit'); continue
    todo.append((f'a list of words that documents have, {n:,} wanted', psql(f'select length(search) from z_places.made_lists where n = -{n}'), f'(select search from z_places.made_lists where n = -{n})', None))
for name, n, words, no in todo:
    text = f"""set statement_timeout = '{LIMIT}s'; checkpoint; select count(*) from {evict}(); begin;
create temp table w on commit drop as select {words} as search; select count(*) from {evict}();
create temp table t (o int, at timestamptz, lsn pg_lsn, n int) on commit drop;
insert into t values (1, clock_timestamp(), pg_current_wal_insert_lsn(), 0);
do $$ declare k int; begin k := z_places.put_rows(2000000000, (select search from w)); insert into t values (2, clock_timestamp(), pg_current_wal_insert_lsn(), k); end $$;
select count(*) from {evict}(); insert into t values (3, clock_timestamp(), pg_current_wal_insert_lsn(), 0);
do $$ declare k int; begin k := z_places.take_rows({no or 2000000000}, (select search from w)); insert into t values (4, clock_timestamp(), pg_current_wal_insert_lsn(), k); end $$;
select 'GOT', round(extract(epoch from b.at - a.at)::numeric, 2), b.n, round((b.lsn - a.lsn) / 1048576, 1), round(extract(epoch from d.at - c.at)::numeric, 2), d.n, round((d.lsn - c.lsn) / 1048576, 1) from t a, t b, t c, t d where a.o = 1 and b.o = 2 and c.o = 3 and d.o = 4; rollback;"""
    got = psql(text, True); got = [l for l in (got or '').splitlines() if l.startswith('GOT')]
    if not got: print(f'{name}, {int(n):,} different words: no answer in {LIMIT} s, or refused', flush=True); continue
    _, a, rows, log, b, gone, log2 = got[0].split('\t'); out.write(json.dumps(dict(kind='longest', name=name, words=int(n), write_s=float(a), rows=int(rows), write_mb=float(log), remove_s=float(b), gone=int(gone), remove_mb=float(log2))) + '\n'); out.flush()
    print(f"LONGEST {name}, {int(n):,} different words | written: {float(a):.2f} s, {int(rows):,} rows, {float(log):.1f} MB of log | removed: {float(b):.2f} s, {int(gone):,} rows, {float(log2):.1f} MB | the limit of a statement is 30 s: {'KEPT' if max(float(a), float(b)) < 30 else 'NOT KEPT'}", flush=True)
psql('drop table if exists z_places.made_lists; vacuum z_places.document_words;'); sys.exit(0)
