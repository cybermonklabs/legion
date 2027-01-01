"""planned.py <rows> <out.jsonl> <port> <numbers> keep|plan: keep asks each search once and has the program hold its ranking by words of every kind but the documents; plan explains each held ranking once, alone, and counts the blocks of each table around it. It prints numbers alone, and keeps of a plan no text"""
import json, os, re, subprocess, sys, time, urllib.parse as u, urllib.request as r
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__))); import rt
rows = {str(x['n']): x for x in json.load(open(sys.argv[1]))}; out, port, numbers, what = sys.argv[2], int(sys.argv[3]), sys.argv[4].split(','), sys.argv[5]
def get(path):
    try:
        with r.urlopen(f'http://127.0.0.1:{port}{path}', timeout=900) as a: return a.status, a.read().decode()
    except r.HTTPError as e: return e.code, e.read().decode()[:200]
if what == 'keep':
    bad = []
    for n in numbers:
        got = rt.search(port, rows[n], 0, wait=60) if n in rows else None; held = get(f'/_keep?kind=restwords&name={n}') if got else (0, 'no such row')
        if not got or got['status'] != 200 or held[0] != 200 or int(held[1]) < 2: bad.append((n, got and got['status'], held))
    print(f'WARM kept {len(numbers) - len(bad)} of {len(numbers)} rankings', bad[:4]); sys.exit(2 if bad else 0)
DB = os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + json.loads(get('/_database')[1])
NAMES = ('heap read', 'heap hit', 'index read', 'index hit', 'outside read', 'outside hit')
def counted():
    got = subprocess.run(['psql', DB, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-c', "select json_object_agg(relname, array[coalesce(heap_blks_read, 0), coalesce(heap_blks_hit, 0), coalesce(idx_blks_read, 0), coalesce(idx_blks_hit, 0), coalesce(toast_blks_read, 0) + coalesce(tidx_blks_read, 0), coalesce(toast_blks_hit, 0) + coalesce(tidx_blks_hit, 0)]) from pg_statio_user_tables where schemaname = 'public'"], capture_output=True, text=True)
    if got.returncode: sys.exit('PROVES NOTHING: the counts of blocks could not be read')
    return json.loads(got.stdout)
KEEP = {'Node Type', 'Relation Name', 'Index Name', 'Alias', 'Subplan Name', 'Parent Relationship', 'Actual Rows', 'Actual Loops', 'Plan Rows', 'Workers Planned', 'Workers Launched', 'Parallel Aware'}
def bare(p): return {k: v for k, v in p.items() if k in KEEP or k.startswith(('Rows Removed', 'Shared ', 'Temp ', 'Exact Heap', 'Lossy Heap', 'Heap Fetches', 'Index Searches'))} | ({'Plans': [bare(x) for x in p['Plans']]} if p.get('Plans') else {})
def nodes(p):
    yield p
    for x in p.get('Plans', []): yield from nodes(x)
times = lambda p, k='Actual Rows': round(p.get(k, 0) * p.get('Actual Loops', 1)); failed = []
with open(out, 'w') as keep:
    for n in numbers:
        time.sleep(1.2); a = counted(); state, text = get(f'/_planned?name={n}'); time.sleep(1.2); b = counted()
        if state != 200: code = re.search(r'SQLSTATE \w{5}', text); failed.append(n); print(f'PLAN {n}: FAILED {state}', code.group(0) if code else ''); continue
        one = json.loads(text)[0]; top = one['Plan']; every = list(nodes(top)); blocks = {t: d for t, v in b.items() if any(d := [y - x for x, y in zip(a.get(t, [0] * 6), v)])}
        found = sum(times(p) for p in every if p['Node Type'] == 'Bitmap Index Scan' and p.get('Index Name', '').startswith('search_text_versions')) + sum(times(p) + times(p, 'Rows Removed by Filter') + times(p, 'Rows Removed by Index Recheck') for p in every if p['Node Type'] in ('Index Scan', 'Index Only Scan') and p.get('Relation Name') == 'search_text_versions')
        kept = [p for p in every if p.get('Relation Name') == 'search_text_versions' and p['Node Type'] != 'Bitmap Index Scan']; row = dict(n=n, ms=round(one['Execution Time']), planning_ms=round(one['Planning Time']), found=found, kept=sum(times(p) for p in kept), removed=sum(times(p, 'Rows Removed by Filter') for p in kept), rechecked_away=sum(times(p, 'Rows Removed by Index Recheck') for p in kept), read=top.get('Shared Read Blocks'), hit=top.get('Shared Hit Blocks'), wait_ms=round(top.get('Shared I/O Read Time', 0)), blocks=blocks, plan=bare(top)); keep.write(json.dumps(row) + '\n'); keep.flush()
        seen = sum(d[0] + d[2] + d[4] for d in blocks.values()); print(f"PLAN {n}: {row['ms']} ms | found by the index {found:,}, kept {row['kept']:,}, removed by the filter {row['removed']:,} | read {row['read']:,} hit {row['hit']:,}, the tables' own counts say read {seen:,} | " + '; '.join(f'{t} ' + ' '.join(f'{k} {v:,}' for k, v in zip(NAMES, d) if v) for t, d in sorted(blocks.items(), key=lambda kv: -sum(kv[1][::2]))[:6]))
print(f'PLANS {len(numbers) - len(failed)} of {len(numbers)}', failed or ''); sys.exit(2 if failed else 0)
