"""words-owed.py <not read> <out dir> db=<database> [table=z_places.documents] [owe=30]: how long a plain read takes that finds the documents whose rows of words are still owed, with no index for it: in memory and once from emptied memory, with none owed and with a few. The few are made in a transaction that is taken back."""
import json, os, re, statistics as S, subprocess, sys
opt = dict(x.split('=', 1) for x in sys.argv[3:]); T = opt.get('table', 'z_places.documents'); OWE = int(opt.get('owe', 30)); dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']
def stop(text): print('PROVES NOTHING:', text); sys.exit(2)
def sure(sql):
    got = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1'], input=sql, capture_output=True, text=True, timeout=3000)
    if got.returncode: stop('the database refuses: ' + re.sub(r"'[^']*'", "'…'", got.stderr)[:300])
    return got.stdout
READ = f'select artifact_id, number from {T} where search is not null and words_version is distinct from number limit 32'
evict = sure("select p.oid::regproc from pg_proc p where p.proname = 'pg_buffercache_evict_all'").strip()
if not evict: stop('nothing here can empty the memory')
pages, rows, dead, total = sure(f"select pg_relation_size('{T}') / 8192, (select count(*) from {T}), coalesce((select n_dead_tup from pg_stat_all_tables where relid = '{T}'::regclass), 0), pg_size_pretty(pg_total_relation_size('{T}'))").split('\t'); owed = int(sure(f'select count(*) from {T} where search is not null and words_version is distinct from number'))
print(f"TABLE {int(rows):,} documents, {int(pages):,} pages of rows, all with indexes and outside parts {total.strip()}, dead rows counted {int(dead):,} | owed before the test {owed} | {sure('show shared_buffers').strip()} of memory, helpers allowed {sure('show max_parallel_workers_per_gather').strip()}", flush=True)
if owed: print('SOME ARE OWED ALREADY, so the first case is not "none owed"')
def nodes(x):
    yield x
    for y in x.get('Plans', []): yield from nodes(y)
ask = f"select '==';\nexplain (analyze, buffers, format json) {READ};\n"; worst = 0
for few in (0, OWE):
    for helpers in ('as set', 'none'):
        text = sure('begin;\n' + (f"update {T} d set words_version = d.number - 1 from (select artifact_id from {T} where search is not null order by md5(artifact_id::text || 'owed') limit {few}) f where f.artifact_id = d.artifact_id;\n" if few else '') + ('set local max_parallel_workers_per_gather = 0;\n' if helpers == 'none' else '') + ask * 9 + f"select count(*) from {evict}();\n" + ask + 'rollback;\n')
        runs = [json.loads(re.sub(r'\]\s*\d*\s*$', ']', x.strip()))[0] for x in text.split('==')[1:]]; warm, cold = runs[2:9], runs[9]; ms = [x['Execution Time'] for x in warm]; top = warm[-1]['Plan']; worst = max(worst, S.median(ms)) if not few else worst
        print(f"OWED {few or owed}, helpers {helpers}: {top['Actual Rows']:g} found | in memory {S.median(ms):.1f} ms in the middle of 7, largest {max(ms):.1f}, pages {top['Shared Hit Blocks'] + top['Shared Read Blocks']:,}, from disk {top['Shared Read Blocks']:,} | from emptied memory {cold['Execution Time']:.1f} ms, pages {cold['Plan']['Shared Hit Blocks'] + cold['Plan']['Shared Read Blocks']:,}, from disk {cold['Plan']['Shared Read Blocks']:,} | plan: " + ' > '.join(n['Node Type'] + (f" ({n['Workers Launched']} started)" if 'Workers Launched' in n else '') for n in nodes(top)), flush=True)
print(f"NONE OWED: {worst:.1f} ms in memory, the slower of the two ways; the limit is 25 ms"); sys.exit(0)
