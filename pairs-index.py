"""pairs-index.py <not read> <out dir> db=<database with the migrations of the word pairs> [mem=1GB] [helpers=0]: the index of word pairs as the background worker builds it: the migration's own statement, concurrently, with the memory and the helpers that the program's own runner sets (pgmigrate/lock.go). Tells its time, its log, its size, and the size of the table and of its other indexes."""
import json, os, re, subprocess, sys, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); T = 'public.search_text_versions'; I = T + '_word_pairs'
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', ' | '], input=text, capture_output=True, text=True)
    if g.returncode: print('PROVES NOTHING: a statement failed:', g.stderr[:300], flush=True); sys.exit(2)
    return g.stdout.strip()
if psql("select to_regprocedure('public.word_pairs(tsvector, text)') is null") == 't': print('PROVES NOTHING: the migrations are not there'); sys.exit(2)
print('BEFORE: the index stands and is valid:', psql(f"select coalesce((select indisvalid and indisready from pg_index where indexrelid = to_regclass('{I}'))::text, 'there is none')"), '| cost of the function', psql("select procost from pg_proc where oid = 'public.word_pairs(tsvector, text)'::regprocedure"), flush=True)
psql(f'drop index if exists {I};'); psql('checkpoint;'); lsn = psql('select pg_current_wal_lsn()'); t = time.monotonic()
psql(f"set statement_timeout = 0;\nset maintenance_work_mem = '{opt.get('mem', '1GB')}';\nset max_parallel_maintenance_workers = {opt.get('helpers', '0')};\ncreate index concurrently if not exists search_text_versions_word_pairs on {T}\n    using gin (public.word_pairs(search, kind)) with (fastupdate = off);")
took = time.monotonic() - t; mb = lambda what: psql(f'select round(({what}) / 1048576.0)')
log = psql(f"select round(pg_wal_lsn_diff(pg_current_wal_lsn(), '{lsn}') / 1048576)")
print(f"BUILT concurrently in {took:.0f} s with {opt.get('mem', '1GB')} and at most {opt.get('helpers', '0')} helpers, {log} MB of log, valid: {psql(f'select indisvalid from pg_index where indexrelid = {chr(39)}{I}{chr(39)}::regclass')}", flush=True)
print(f"SIZE in MB: the index of pairs {mb(f'pg_relation_size({chr(39)}{I}{chr(39)})')} | the table {mb(f'pg_table_size({chr(39)}{T}{chr(39)})')}, of it the rows {mb(f'pg_relation_size({chr(39)}{T}{chr(39)})')} | all its indexes {mb(f'pg_indexes_size({chr(39)}{T}{chr(39)})')}", flush=True)
print('EACH INDEX in MB: ' + ', '.join(l for l in psql(f"select i.indexrelid::regclass::text || ' ' || round(pg_relation_size(i.indexrelid) / 1048576.0) from pg_index i where i.indrelid = '{T}'::regclass order by pg_relation_size(i.indexrelid) desc").split('\n')), flush=True)
psql(f'vacuum (analyze) {T};'); print('ROWS:', psql(f"select reltuples::bigint from pg_class where oid = '{T}'::regclass"), flush=True)
