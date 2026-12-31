# loaded.py <claude|codex> [directory]: each tool call as it came live and as it comes after a restart.
import json, sys

L = 'dev.theorem.legion/'
p = sys.argv[1]
d = sys.argv[2] if len(sys.argv) > 2 else '/work/infra-8609/dispatch-acp/live2/lines'


def read(name):
    return [json.loads(l) for l in open(f'{d}/{p}-{name}.jsonl')]


def merged(rows):
    calls = {}
    for r in rows:
        u = r['update']
        if u['sessionUpdate'] not in ('tool_call', 'tool_call_update'):
            continue
        c = calls.setdefault(u['toolCallId'], {'lines': [], 'session': r['sessionId'], '_meta': {}})
        c['lines'].append(u['sessionUpdate'] + '@' + str(r['_meta'][L + 'line']))
        for k, v in u.items():
            if k == '_meta':
                for a, b in v.items():
                    c['_meta'].setdefault(a, {}).update(b) if isinstance(b, dict) else c['_meta'].__setitem__(a, b)
            elif k not in ('sessionUpdate', 'toolCallId') and v is not None:
                c[k] = v
    return calls


def say(c):
    if c is None:
        return 'NOT THERE'
    m = c['_meta']
    blocks = []
    for b in c.get('content') or []:
        if b['type'] == 'diff':
            blocks.append(f"diff(old={None if b.get('oldText') is None else len(b['oldText'])},new={len(b['newText'])},meta={b.get('_meta')})")
        else:
            blocks.append(b['type'])
    out = m.get('terminal_output_delta', {}).get('data')
    return {
        'n': len(c['lines']), 'first': c['lines'][0], 'status': c.get('status'), 'kind': c.get('kind'), 'name': c.get('name'),
        'title': str(c.get('title'))[:60], 'locations': c.get('locations'), 'content': blocks,
        'rawInput': sorted(c['rawInput']) if isinstance(c.get('rawInput'), dict) else c.get('rawInput'),
        'rawOutput': type(c['rawOutput']).__name__ + ':' + json.dumps(c['rawOutput'])[:60] if 'rawOutput' in c else None,
        'output': None if out is None else out[:40], 'exit': m.get('terminal_exit', {}).get('exit_code', 'none'),
        'toolResponse': sorted(m.get('claudeCode', {}).get('toolResponse', {})) if isinstance(m.get('claudeCode', {}).get('toolResponse', {}), dict) else 'other',
        'root': c['session'][:8],
    }


live, loaded = read('tools'), read('tools-loaded')
for name, rows in (('live', live), ('loaded', loaded)):
    kinds = {}
    for r in rows:
        kinds[r['update']['sessionUpdate']] = kinds.get(r['update']['sessionUpdate'], 0) + 1
    at = [r['_meta'][L + 'line'] for r in rows if L + 'at' in r['_meta']]
    print(name, len(rows), 'lines;', kinds)
    print('   with at:', len(at), {k: sum(1 for r in rows if L + 'at' in r['_meta'] and r['update']['sessionUpdate'] == k) for k in kinds if any(L + 'at' in r['_meta'] and r['update']['sessionUpdate'] == k for r in rows)})
    print('   sessions:', {s[:60]: sum(r['sessionId'] == s for r in rows) for s in {r['sessionId'] for r in rows}})
a, b = merged(live), merged(loaded)
print('calls live', len(a), 'loaded', len(b), 'only loaded', [k for k in b if k not in a])
for k in list(a) + [k for k in b if k not in a]:
    print('==', k)
    x, y = say(a.get(k)), say(b.get(k))
    if isinstance(x, dict) and isinstance(y, dict):
        print('   same:', {f: x[f] for f in x if x[f] == y[f]})
        for f in x:
            if x[f] != y[f]:
                print(f'   {f}: live {x[f]}  | loaded {y[f]}')
    else:
        print('   live', x, '\n   loaded', y)
