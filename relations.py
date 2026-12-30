"""relations.py <port> <dsn> <matrix.jsonl> <replay.json>: which tables a server's past-time reads scan, by PostgreSQL's own counters, which hold what a function or a view reads as well. Every read of the matrix and every search of the replay is sent twice, to a server that nobody else asks."""
import json, subprocess, sys, time, urllib.parse as u, urllib.request as r
port, dsn, matrix, replay = sys.argv[1:5]; reads = {}
WRITTEN = ['comment_list_marks', 'comment_watermarks', 'backlink_pending', 'backlink_marks', 'backlink_counts', 'issue_folds', 'issues_never_appended', 'search_items']  # what the triggers of the six tables write, and the table of the older index
for line in map(json.loads, open(matrix)):
    if 'target' in line and 'as_of=' in line['target']: reads[(line['target'], line['who'])] = f"{line['route']} {line['shape']}"
for row in json.load(open(replay)): reads[(row['target'] + '&' + u.urlencode({'as_of': row['as_of']}), 'alice')] = f"{row['route']} row {row['n']}"
def counts():
    time.sleep(12)  # a session that rests hands its counters over within 10 s
    out = subprocess.run(['psql', dsn, '-XAtq', '-F', ' ', '-c', "select relname, coalesce(seq_scan, 0) + coalesce(idx_scan, 0), n_live_tup from pg_stat_user_tables where schemaname = 'public'"], capture_output=True, text=True, check=True).stdout
    return {l.split()[0]: int(l.split()[1]) for l in out.splitlines()}
def empty(table): return subprocess.run(['psql', dsn, '-XAtqc', f'select not exists (select from public."{table}")'], capture_output=True, text=True, check=True).stdout.strip() == 't'
a = counts(); b = counts(); rest = {t: n - a.get(t, 0) for t, n in b.items() if n != a.get(t, 0)}; print('SCANNED while nothing is asked, in 12 s:', rest or 'none'); failed = []
for turn in range(2):
    for (target, who), name in reads.items():
        try:
            with r.urlopen(r.Request(f'http://127.0.0.1:{port}{target}', headers={'Z-As': who, 'Z-Embed': '0'}), timeout=600) as answer: answer.read()
        except r.HTTPError as e: failed.append((name, e.code)) if e.code != 404 else None
c = counts(); found = {t: n - b.get(t, 0) for t, n in c.items() if n != b.get(t, 0)}; print(f'SCANNED by {len(reads)} past-time reads, each sent twice, {len(failed)} failed {failed[:3]}: {len(found)} tables')
for t, n in sorted(found.items(), key=lambda x: -x[1]): print(f"SCANNED {t}: {n}{', and it is empty' if empty(t) else ''}")
print('SCANNED of the tables that the triggers write, and search_items:', {t: found[t] for t in WRITTEN if t in found} or 'none of ' + ', '.join(WRITTEN)); sys.exit(1 if failed or any(t in found for t in WRITTEN) else 0)
