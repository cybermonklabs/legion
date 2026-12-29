"""tableuse.py <replay.json> <port> <out.jsonl>: for every search by meaning of the replay, at the row's past time, whether each of its lists came from search_vectors or fell back to embeddings, read in the plan of its page statement."""
import collections, json, sys, urllib.parse as u, urllib.request as r
rows, port, out = json.load(open(sys.argv[1])), sys.argv[2], open(sys.argv[3], 'w')
def get(path, headers={}):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers=headers), timeout=600) as a: return a.status, a.read().decode(), a.headers.get('Dispatch-As-Of')
    except r.HTTPError as e: return e.code, e.read().decode(), None
def walk(n, found, name=''):
    name = n.get('Subplan Name') or name; kind = next((k for k in ('issue', 'ask_part', 'message_block') if f"'{k}'" in json.dumps({k: v for k, v in n.items() if k != 'Plans'})), None)
    if n.get('Relation Name') == 'embeddings': found.append(('embeddings', kind, n['Actual Loops'], n['Node Type']))
    if n.get('Function Name') == 'search_vectors_nearest': found.append(('table', kind, n['Actual Loops'], n['Node Type']))
    for c in n.get('Plans', []): walk(c, found, name)
count, fell, unread = collections.Counter(), [], []
for row in rows:
    if row['mode'] != 'meaning': continue
    get('/_explain'); status, _, past = get(row['target'] + '&' + u.urlencode({'as_of': row['as_of']}), {'Z-Embed': '0'}); state, text, _ = get('/_explain')
    page = json.loads(text).get('page') if state == 200 else None
    if status != 200 or not page: unread.append((row['n'], status, state)); continue
    if not past: unread.append((row['n'], 'the answer names no past time')); continue
    if not count['rows'] and not unread: open(sys.argv[3] + '.plan', 'w').write(json.dumps(page))
    found = []; walk(page[0]['Plan'], found); table = sum(l > 0 for w, _, l, _ in found if w == 'table'); back = sum(l > 0 for w, _, l, _ in found if w == 'embeddings'); count['lists from the table'] += table - back; count['lists that fell back'] += back; count['rows'] += 1
    if not table: unread.append((row['n'], 'no read of the table', found[:3]))
    if back: fell.append(row['n'])
    out.write(json.dumps(dict(n=row['n'], table=table, fell_back=back, ms=page[0]['Execution Time'])) + '\n')
print(f"TABLE USE {dict(count)}; rows with a list that fell back: {len(fell)} {fell[:20]}; not read: {unread[:6]}"); sys.exit(1 if unread or not count['rows'] else 0)
