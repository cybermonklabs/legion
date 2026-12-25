#!/usr/bin/env python3
"""judge-audit.py TAG...: read every storeaudit report line of the fetched group Jobs (art/TAG--<target>/test.log,
splitlogs.py) and judge c-switch's and c-messages' conditions from the recorded facts and the register at wt3, apart
from each target's own verdict. Prints one PROBLEM line per condition a report breaks, then the coverage tables."""
import json
import re
import sys
from collections import defaultdict
from datetime import datetime, timedelta
from pathlib import Path

D = Path('/legion/scratch/tmp/tester9444')
REG = json.loads((D / 'wt3/packages/envoy/internal/storesites/sites.json').read_text())
SWITCH = 'ENVOY_STREAMS_OPERATOR_MADE'
CAP = 3.0
problems = []


def seconds(text):
    if not text:
        return 0.0
    total = 0.0
    for n, unit in re.findall(r'([0-9.]+)(h|ms|µs|us|ns|m|s)', text):
        total += float(n) * {'h': 3600, 'm': 60, 's': 1, 'ms': 1e-3, 'us': 1e-6, 'µs': 1e-6, 'ns': 1e-9}[unit]
    return total


def moment(text):
    m = re.match(r'(.*?)(\.\d+)?Z$', text)
    return datetime.fromisoformat(m.group(1)) + timedelta(seconds=float(m.group(2) or 0))


def holds(want, have):
    """A register settings condition: '<set>' is any non-empty value, '' unset, else that value or one of a list."""
    for k, v in want.items():
        got = have.get(k, '')
        if v == '<set>':
            if not got:
                return False
        elif got != v:
            return False
    return True


def needed(process, settings):
    return {s['name'] for s in REG['stores'] for n in s.get('needed_by', []) if n['process'] == process and holds(n.get('settings', {}), settings)}


def listed(process, settings):
    return {s['store'] for s in REG['sites'] for r in s['reached'] if r['process'] == process and holds(r.get('settings', {}), settings)}


MAKER = {s['name']: s.get('maker', {}).get('kind') for s in REG['stores']}
REPAIR = {'buckets-create': 'envoy-infra buckets create', 'row': 'makes no store: the topology Job makes it from its table', 'session-listener': "makes no store: restart the hub's session listener (envoy-nats-listener), whose start makes it"}


def say(run, text):
    problems.append('PROBLEM %s: %s' % (run, text))


runs, seen = [], {}
for tag in sys.argv[1:]:
    for f in sorted((D / 'art').glob(tag + '--*/test.log')):
        text = f.read_text(errors='replace')
        tests = re.findall(r'^[\x00-\x1f]*--- (PASS|FAIL|SKIP): (Test\w+) \(([0-9.]+)s\)', text, re.M)
        label = f.parent.name.split('--', 1)[1]
        seen[label] = tests
        for m in re.finditer(r'report (\{.*\})$', text, re.M):
            r = json.loads(m.group(1))
            r['_label'], r['_test'] = label, tests[-1][1] if tests else '?'
            runs.append(r)

for r in runs:
    s, p, b, hub = r['settings'], r['process'], r['build'], r['hub']
    r['_id'] = '%s %s %s [%s] %s' % (p, b, hub, r['grant'][:40], r['_label'].replace('storeaudit_test', 't'))
    on = s.get(SWITCH) == '1'
    writes = {k: v for k, v in (r.get('writes') or {}).items() if v}
    if on and writes:
        say(r['_id'], 'writes with the variable set: %s' % writes)
    if not on and not writes:
        say(r['_id'], 'the control saw no write')
    for field in ('unrecorded', 'records_with_no_listed_site', 'account_problems', 'observation_problems', 'failed_readiness_reads'):
        if r.get(field):
            say(r['_id'], '%s: %s' % (field, str(r[field])[:300]))
    if not r.get('account_read'):
        say(r['_id'], 'read no connection of the account')
    lasted = 0.0
    for i, st in enumerate(r['starts']):
        began, ended = moment(st['began']), moment(st['ended'])
        frm = began + timedelta(seconds=seconds(st.get('served_after')))
        lasted += (ended - frm).total_seconds()
        if not st.get('period_cap_line'):
            say(r['_id'], 'start %d warned of no cap' % (i + 1))
        if st['exited_before_stop'] and st.get('served_after'):
            say(r['_id'], 'start %d served and exited by itself, code %d' % (i + 1, st['exit_code']))
        if st['readiness_read'] and b == 'untagged':
            if not st['readiness_reads'] or not st.get('first_readiness_read') or not st.get('last_readiness_read'):
                say(r['_id'], 'start %d: readiness reads %d, first %s, last %s' % (i + 1, st['readiness_reads'], st.get('first_readiness_read'), st.get('last_readiness_read')))
            else:
                span = (moment(st['last_readiness_read']) - moment(st['first_readiness_read'])).total_seconds()
                run = (ended - frm).total_seconds()
                if span < run - 1.5 or st['readiness_reads'] < 5 * span:
                    say(r['_id'], 'start %d: %d reads over %.1fs of a %.1fs start' % (i + 1, st['readiness_reads'], span, run))
    r['_lasted'] = lasted
    floor = seconds(r.get('floor'))
    if floor and lasted < floor - 0.05:
        excused = any('is not judged' in n for n in r.get('notes') or [])
        (r.setdefault('_excused', []) if excused else problems).append('PROBLEM %s: lasted %.1fs of a floor of %.1fs' % (r['_id'], lasted, floor))
    if len(r['starts']) != 2 and on:
        say(r['_id'], '%d starts' % len(r['starts']))
    lacks = re.search(r' less (\S+)$', hub)
    r['_lacks'] = lacks.group(1) if lacks else ''
    want, stores = needed(p, s), {q.split(' ', 1)[-1] for q in r.get('requested') or []}
    r['_needed'], r['_stores'] = want, stores
    unlisted = {q for q in stores if q and q not in listed(p, s)}
    if on and b == 'untagged' and unlisted:
        say(r['_id'], 'requested stores the list names for no site of it: %s' % sorted(unlisted))
    whole = hub.startswith('first') or hub == 'applied'
    if on and whole:
        for i, st in enumerate(r['starts']):
            if not st.get('served_after'):
                say(r['_id'], 'start %d never served' % (i + 1))
        if b == 'untagged' and want - stores:
            say(r['_id'], 'requested nothing on the needed %s' % sorted(want - stores))
    if 'empty' in hub:
        for i, st in enumerate(r['starts']):
            if st.get('served_after'):
                say(r['_id'], 'start %d served on the empty hub' % (i + 1))
        if not r.get('stores_named'):
            say(r['_id'], 'named no store on the empty hub')
    if r['_lacks']:
        store, kind = r['_lacks'], MAKER.get(r['_lacks'])
        lines = [l for l in r.get('stores_named') or [] if store in l or store.replace('KV_', '', 1) in l]
        repair = REPAIR.get(kind, '?')
        good = [l for l in lines if repair.lower() in l.lower().replace('\\"', '"')]
        if not good:
            say(r['_id'], 'no line names it with "%s" (maker %s); lines: %s' % (repair, kind, [l[:260] for l in lines[:2]]))
        elif kind != 'buckets-create' and not any('not found' in l for l in good):
            say(r['_id'], 'no such line holds the server\'s answer: %s' % good[0][:300])
        if b == 'untagged' and store not in stores:
            say(r['_id'], 'requested nothing on it')
        for i, st in enumerate(r['starts']):
            if b == 'untagged' and kind != 'buckets-create' and st.get('served_after'):
                n = st.get('naming_lines_after_serving')
                at = [t for m in st.get('missing_stores_named_after_serving') or [] if m['store'] == store for t in m['at']]
                if (n or 0) < 2 or len(at) != n:
                    say(r['_id'], 'start %d served and named it %s times, at %s' % (i + 1, n, at))
                gaps = [(moment(y) - moment(x)).total_seconds() for x, y in zip(at, at[1:])]
                r.setdefault('_gaps', []).append((n, max(gaps) if gaps else None))

print('\n'.join(problems) or 'NO PROBLEMS')
print('\nTARGETS %d, reports %d; not one passing test: %s' % (len(seen), len(runs), sorted(l for l, t in seen.items() if not any(x[0] == 'PASS' for x in t) or any(x[0] == 'FAIL' for x in t))))
print('SKIPPED %s' % sorted((l, x[1]) for l, t in seen.items() for x in t if x[0] == 'SKIP'))
table = defaultdict(list)
for r in runs:
    table[(r['process'], re.sub(r' less .*', ' less one', r['hub']), 'on' if r['settings'].get(SWITCH) == '1' else 'off')].append(r)
for k, rs in sorted(table.items()):
    print('%-60s runs %3d: %s' % (' | '.join(k), len(rs), ', '.join('%s/%s' % (r['build'][:3], r['grant'].split(',')[0][:24]) for r in rs[:8])))
for p in sorted({r['process'] for r in runs}):
    alone = {b: {r['_lacks'] for r in runs if r['process'] == p and r['_lacks'] and r['build'] == b} for b in ('untagged', 'storeaudit')}
    want = set().union(*[r['_needed'] for r in runs if r['process'] == p and r['_lacks']] or [set()])
    print('MISSING-ALONE %s: needed %d, untagged %d, storeaudit %d; without a run: %s' % (p, len(want), len(alone['untagged']), len(alone['storeaudit']), sorted((want - alone['untagged']) | (want - alone['storeaudit']))))
for r in runs:
    if r.get('_gaps'):
        print('NAMED %s: %s (lines, longest gap in s, per start)' % (r['_id'], ['%s/%s' % (n, '%.1f' % g if g is not None else '-') for n, g in r['_gaps']]))
for r in runs:
    if r['hub'].startswith('first'):
        print('FIRST %s\n  events: %s\n  tasks: %s' % (r['_id'], [e[:110] for e in r['events'] or []], [t[:150] for t in r['periodic_tasks'] or []]))
