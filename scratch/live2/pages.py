# pages.py <directory of the run's files> <agent> [measured.txt]: are the rows of Dispatch's pages the rows of the
# agent's log? What is expected comes from the raw lines alone. Faults are planted first, and each must be found.
import copy, gzip, json, re, sys

d, n = sys.argv[1], sys.argv[2]
lines = [json.loads(l) for l in gzip.open(f'{d}/long-{n}-lines.jsonl.gz', 'rt')]
pages = json.load(gzip.open(f'{d}/long-{n}-pages.json.gz', 'rt'))
L = 'dev.theorem.legion/line'


def words(c):
    if c is None:
        return ''
    if isinstance(c, dict):
        c = [c]
    return ''.join(b.get('text', '') if b['type'] == 'text' else '' for b in c)


users, begun, ended, said, thought, last, place = [], [], [], '', '', None, {}
message = object()
for l in lines:
    u, at = l['update'], l['_meta'][L]
    k = u['sessionUpdate']
    if k == 'user_message_chunk':
        if u.get('messageId') and u['messageId'] == message:
            users[-1][1] += words(u['content'])
        else:
            users.append([at, words(u['content'])])
        message, last = u.get('messageId'), ('user', at)
        continue
    if k in ('agent_message_chunk', 'agent_thought_chunk', 'tool_call'):
        message = object()
    if k == 'agent_message_chunk':
        said, last = said + words(u['content']), ('said', words(u['content']))
    elif k == 'agent_thought_chunk':
        thought += words(u['content'])
    elif k in ('tool_call', 'tool_call_update'):
        if k == 'tool_call' and u['toolCallId'] not in begun:
            begun.append(u['toolCallId'])
        if (u.get('status') in ('completed', 'failed') or (u.get('_meta') or {}).get('terminal_exit') is not None) and u['toolCallId'] not in place:
            place[u['toolCallId']] = at
            ended.append(u['toolCallId'])
            last = ('ended', u['toolCallId'])


def rows(page):
    return [f for f in page['frames'] if f['kind'] in ('message', 'tool-result')]


def tail(whole, part):
    return part == whole[len(whole) - len(part):] and len(part) > 0


def faults(pages, all_of_them):
    bad, r = [], [x for p in reversed(pages) for x in rows(p)]
    messages, results = [x['message'] for x in r if x['kind'] == 'message'], [x['result'] for x in r if x['kind'] == 'tool-result']
    ids = [m['id'] for m in messages] + [x['toolCallId'] for x in results]
    if len(ids) != len(set(ids)):
        bad.append(f'{len(ids) - len(set(ids))} rows are there twice')
    order = [int(re.match(r'\d+', x['message']['historyTie']).group()) if x['kind'] == 'message' else place.get(x['result']['toolCallId'], -1) for x in r]
    if any(a > b for a, b in zip(order, order[1:])):
        bad.append('the rows are not in the order of the lines')
    got_users = [[int(m['id'][2:]), ''.join(p['text'] for p in m['parts'])] for m in messages if m['role'] == 'user' and not m.get('eventKind')]
    parts = [p for m in messages if m['role'] == 'assistant' for p in m['parts']]
    got = {
        'user messages': (users, got_users), 'begun calls': (begun, [p['toolCallId'] for p in parts if p['type'] == 'tool-call']),
        'results': (ended, [x['toolCallId'] for x in results]), 'reply text': (said, ''.join(p['text'] for p in parts if p['type'] == 'text')),
    }
    if thought and all_of_them:
        got['thoughts'] = (thought, ''.join(p['text'] for p in parts if p['type'] == 'reasoning'))
    for name, (want, have) in got.items():
        if want != have if all_of_them else not tail(want, have):
            bad.append(f'{name}: not the {"whole" if all_of_them else "end"} of the log ({len(have)} of {len(want)})')
    newest = r[-1] if r else None
    ok = newest and {'user': lambda: newest['kind'] == 'message' and newest['message']['id'] == f'u:{last[1]}',
                     'said': lambda: newest['kind'] == 'message' and ''.join(p.get('text', '') for p in newest['message']['parts']).endswith(last[1]),
                     'ended': lambda: newest['kind'] == 'tool-result' and newest['result']['toolCallId'] == last[1]}[last[0]]()
    if not ok:
        bad.append('the newest row is not the newest act of the log')
    return bad


print(f'agent {n}: {len(lines)} lines, {len(pages)} pages, rows of each {[len(rows(p)) for p in pages]}')
print(f'   in the lines: {len(users)} user messages, {len(begun)} calls begun, {len(ended)} ended, {len(said)} characters of replies, newest {last[0]}')
if len(pages) < 12 or not users or not begun or not ended or not said:
    print('UNKNOWN: too little to compare'); sys.exit(2)


def planted(change):
    c = copy.deepcopy(pages[:11])
    change(c)
    return faults(c, False)


def drop(kind):
    def f(c):
        i = next(i for i, x in enumerate(c[4]['frames']) if x['kind'] == kind and i > 5)
        del c[4]['frames'][i]
    return f


controls = {
    'a message left out': planted(drop('message')), 'a result left out': planted(drop('tool-result')),
    'the first row of a page also on the page before': planted(lambda c: c[5]['frames'].append(rows(c[4])[0])),
    'a page left out': planted(lambda c: c.pop(3)), 'without the newest row': planted(lambda c: c[0]['frames'].remove(rows(c[0])[-1])),
    'two pages in the wrong order': planted(lambda c: c.insert(2, c.pop(6))),
}
for name, found in controls.items():
    print('   control,', name + ':', 'FOUND' if found else 'NOT FOUND', found[:1])
for name, some, whole in (('the first page alone', pages[:1], False), ('the first page and ten earlier', pages[:11], False), ('every page', pages, True)):
    bad = faults(some, whole)
    print('  ', name + ':', sum(len(rows(p)) for p in some), 'rows,', 'the same as the log' if not bad else f'NOT the same: {bad}')
if len(sys.argv) > 3:
    ends = [[(lambda x: x['message']['id'] if x['kind'] == 'message' else x['result']['toolCallId'])(rows(p)[i]) for i in (0, -1)] for p in pages]
    seen = same = 0
    for i, l in enumerate(open(sys.argv[3]), 1):
        if l.startswith('MEASURED '):
            m = json.loads(l[9:])
            if m['agent'] == int(n):
                k = 0 if m['step'] == 'open' else int(m['step'].split()[1])
                seen += 1
                same += [m['firstRow'], m['lastRow']] == ends[k]
    print('   timed readings whose first and last row are those of the same page:', same, 'of', seen)
sys.exit(0 if all(controls.values()) and not faults(pages[:11], False) and not faults(pages, True) else 1)
