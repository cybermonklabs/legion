"""trialtargets.py <dsn> <port> <list-targets.json> <paired.jsonl> <out.json>: the lists of the trials with the head's times on this database, and beside each past time with 4% of the issues changed one with 1%."""
import json, subprocess, sys, time, urllib.parse as u, urllib.request as r
dsn, port, targets, paired, out = sys.argv[1:]; targets, was = json.load(open(targets)), {(p['shape'], p['at']): max(p['head']) for p in map(json.loads, open(paired))}
def sql(text): return subprocess.run(['psql', dsn, '-qXAt', '-v', 'ON_ERROR_STOP=1', '-c', text], capture_output=True, text=True, check=True).stdout.strip()
def ms(target):
    began = time.time()
    with r.urlopen(r.Request(f'http://127.0.0.1:{port}{target}', headers={'Z-As': 'alice'}), timeout=60) as a: a.read(); assert a.status == 200
    return (time.time() - began) * 1000
every = int(sql('select count(*) from public.issues')); at = sql(f"""select to_char(t at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') from (select updated_at as t, coalesce(sum(count(*)) over (order by updated_at desc rows between unbounded preceding and 1 preceding), 0) as later from public.issues group by 1) x order by later = 0, abs(later - {every} / 100.0), later limit 1"""); made = []
for t in targets:
    if t['at'] == '4% changed':
        path, query = t['target'].split('?'); q = [(k, at if k == 'as_of' else v) for k, v in u.parse_qsl(query, keep_blank_values=True)]; made.append(dict(t, at='1% changed', target=path + '?' + u.urlencode(q)))
for t in (all_ := targets + made):
    if '%' in t['at']: ms(t['target']); t['was'] = max(ms(t['target']) for _ in range(3))
    else: t['was'] = was[(t['shape'], t['at'])]
changed = {t['at']: sql(f"select count(*) from public.issues where updated_at > '{dict(u.parse_qsl(t['target'].split('?')[1]))['as_of']}'") for t in all_ if '%' in t['at']}
json.dump(all_, open(out, 'w')); assert 0 < int(changed['1% changed']) < int(changed['4% changed']), changed; print(f"TARGETS {len(all_)} reads; of {every} issues changed after the past times: {changed}; '1% changed' is really {100 * int(changed['1% changed']) / every:.2f}%")
