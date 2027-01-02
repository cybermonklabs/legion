"""pairs-build.py <not read> <out dir> db=<database> make=all|common|drop [words=2000] [mem=4GB] [helpers=6]: builds or drops an index of neighbouring words on search_text_versions (pairs.sql), and says what that cost.
all: every pair of a comment, an ask or a message, and -1 for an issue. common: only pairs in which both words are among the <words> most common ones of a sample; any other pair gives no number."""
import os, re, subprocess, sys, time
opt = dict(x.split('=', 1) for x in sys.argv[3:]); MAKE = opt['make']; dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']; T = 'public.search_text_versions'
def sure(sql):
    got = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1'], input=sql, capture_output=True, text=True, timeout=7000)
    if got.returncode: print('PROVES NOTHING: a statement failed:', re.sub(r"'[^']{24,}'", "'…'", got.stderr)[:400]); sys.exit(2)
    return [l.split('\t') for l in got.stdout.splitlines() if l]
if MAKE == 'drop': sure('drop index if exists public.z_pairs_all; drop index if exists public.z_pairs_common;'); print('DROPPED'); sys.exit(0)
sure(open(os.path.join(os.path.dirname(os.path.abspath(__file__)), 'pairs.sql')).read()); size = float(sure(f"select reltuples from pg_class where oid = '{T}'::regclass")[0][0]); share = min(100.0, 100 * 15000 / max(size, 1)); F = 'word_pairs'
if MAKE == 'common':
    F = 'word_pairs_common'; made = sure(f"""with w as (select u.lexeme, count(*) n from {T} v tablesample system ({share}) repeatable (7377) cross join lateral unnest(v.search) u where v.kind <> 'issue' group by 1 order by 2 desc, 1 limit {int(opt.get('words', 2000))})
 select count(*), min(n), format($q$create or replace function z_places.word_pairs_common(search tsvector, kind text) returns integer[] language sql immutable parallel safe as $f$ select case when kind = 'issue' then '{{-1}}'::integer[] else (
 with w as materialized (select u.lexeme, p.at from unnest(search) u cross join lateral unnest(u.positions) p(at) where u.lexeme = any(%L::text[]))
 select coalesce(array_agg(distinct (hashtextextended(a.lexeme || ' ' || b.lexeme, 0) & 4194303)::integer), '{{}}') from w a join w b on b.at = a.at + 1) end $f$;$q$, array_agg(lexeme)) from w""".replace('\n', ' ')); print(f'COMMON WORDS: {made[0][0]}, the rarest of them in {made[0][1]} texts of the sample'); sure(made[0][2] + ';')
for r in sure(f"select v.kind, count(*), round(avg(length(v.search))), round(avg(cardinality(z_places.{F}(v.search, v.kind)))), round(avg(pg_column_size(v.search))) from {T} v tablesample system ({share}) repeatable (7377) group by 1 order by 1"): print(f'SAMPLE {r[0]}: {r[1]} versions, different words {r[2]}, numbers {r[3]}, bytes of the list {r[4]}')
sure(f"drop index if exists public.z_pairs_{MAKE}; checkpoint;"); at = sure('select pg_current_wal_insert_lsn()')[0][0]; t = time.monotonic()
sure(f"set maintenance_work_mem = '{opt.get('mem', '4GB')}'; set max_parallel_maintenance_workers = {opt.get('helpers', '6')}; create index z_pairs_{MAKE} on {T} using gin (z_places.{F}(search, kind)) with (fastupdate = off);"); took = time.monotonic() - t; sure(f'analyze {T};')
size_, words_, log = sure(f"select pg_size_pretty(pg_relation_size('public.z_pairs_{MAKE}')), pg_size_pretty(pg_relation_size('public.search_text_versions_search')), pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '{at}'))")[0]
print(f'BUILT z_pairs_{MAKE} over {size:,.0f} versions in {took:.0f} s with at most {opt.get('helpers', '6')} helpers, {log} of log | size {size_}, the word index beside it {words_}'); sys.exit(0)
