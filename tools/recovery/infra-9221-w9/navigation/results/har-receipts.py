from collections import Counter, defaultdict
from hashlib import sha256
import json
from pathlib import Path
import subprocess
import sys
import tarfile
from urllib.parse import urlsplit

rel = 'stub/nav-column/navigation-sizes-counts-keyboard-hints-and-drawer-at-1024'
repo_prefix = 'packages/dispatch/e2e/__recordings__/'
member_prefix = 'w9-fixture/recordings/'
head = '979b22e8abb62722c2699f39fcf145b039aec93c'
planner = '/api/v1/agents/states?id=019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01'
both = planner + '&id=019a1c02-1e9c-7b3b-9f74-3b6c0d3e4f02'
erased_headers = set('authorization content-encoding content-length cookie date host origin idempotency-key if-none-match referer sec-ch-ua sec-ch-ua-mobile sec-ch-ua-platform set-cookie transfer-encoding user-agent'.split())


def committed(ext):
    return subprocess.check_output(['git', 'show', f'{head}:{repo_prefix}{rel}{ext}'])


def population(label, raw):
    entries = json.loads(raw)['log']['entries']
    if not entries:
        raise SystemExit(f'{label} UNKNOWN: zero recorded requests')
    requests = Counter()
    by_request = defaultdict(list)
    headers = {'request': Counter(), 'response': Counter()}
    for entry in entries:
        request = entry['request']
        parsed = urlsplit(request['url'])
        if (parsed.scheme, parsed.netloc) != ('http', 'dispatch.stub'):
            raise SystemExit(f'{label}: request origin was not normalized')
        key = (request['method'], parsed.path + ('?' + parsed.query if parsed.query else ''), entry['response']['status'])
        requests[key] += 1
        by_request[key].append(entry)
        for kind, counts in headers.items():
            names = {header['name'].lower() for header in entry[kind]['headers']}
            if names & erased_headers or 'cookies' in entry[kind]:
                raise SystemExit(f'{label}: normalized {kind} still contains an erased header or cookie field')
            counts.update(names)
    print(f'{label}: {len(entries)} entries, {len(raw)} bytes, SHA-256 {sha256(raw).hexdigest()}')
    for key in sorted(requests):
        print(f'  {requests[key]} ×', *key)
    for kind, counts in headers.items():
        print(f'  {kind} header names and entry counts: {dict(sorted(counts.items()))}')
    return requests, by_request, headers


def verdict(archive, label):
    try:
        report = json.load(archive.extractfile(f'w9-fixture/{label}.json'))
    except KeyError:
        print(f'{label}: UNKNOWN: report absent')
        return False
    stack = list(report['suites'])
    seen = []
    while stack:
        suite = stack.pop()
        stack.extend(suite.get('suites', []))
        for spec in suite.get('specs', []):
            seen.extend((spec['title'], test['projectName'], result['status']) for test in spec['tests'] for result in test['results'])
    expected = ('navigation sizes, counts, keyboard hints and drawer at 1024', 'stub', 'passed')
    okay = seen == [expected] and [report['stats'][key] for key in ('expected', 'unexpected', 'skipped', 'flaky')] == [1, 0, 0, 0]
    print(f'{label}: {"PASS" if okay else "FAIL"}, {seen}')
    return okay


before_bytes = committed('.har')
before, old_entries, old_headers = population('checked-in 1024', before_bytes)
if before[('GET', both, 200)] != 1 or any(path == planner for _, path, _ in before):
    raise SystemExit('Checked-in HAR control did not show the known single-Planner miss')
print('Control: committed HAR lacks the exact single-Planner GET')
if len(sys.argv) == 1:
    raise SystemExit(1)
with tarfile.open(sys.argv[1], 'r:gz') as archive:
    record_pass = verdict(archive, 'record-1024')
    replay_pass = verdict(archive, 'replay-1024')
    files = {m.name for m in archive.getmembers() if m.isfile() and m.name.startswith(member_prefix)}
    if files != {member_prefix + rel + ext for ext in ('.har', '.scene.json')}:
        raise SystemExit(f'UNKNOWN: expected exactly one HAR and scene, read {sorted(files)}')
    captured = archive.extractfile(member_prefix + rel + '.har').read()
    scene = archive.extractfile(member_prefix + rel + '.scene.json').read()
after, new_entries, new_headers = population('real server 1024', captured)
print(f'HAR byte delta: {len(captured) - len(before_bytes):+d}; scene byte-identical: {scene == committed(".scene.json")}')
print('Added request occurrences:', dict(after - before))
print('Removed request occurrences:', dict(before - after))
for kind in old_headers:
    print(f'{kind} header name delta: +{sorted(new_headers[kind].keys() - old_headers[kind].keys())} -{sorted(old_headers[kind].keys() - new_headers[kind].keys())}')
for key in sorted(before.keys() & after.keys()):
    old, new = old_entries[key], new_entries[key]
    if old == new:
        continue
    changed = set()
    changed_headers = {'request': set(), 'response': set()}
    body_sizes = []
    for previous, recorded in zip(old, new):
        for side in changed_headers:
            left, right = previous[side], recorded[side]
            changed.update(f'{side}.{field}' for field in left.keys() | right.keys() if left.get(field) != right.get(field))
            old_values = {field['name'].lower(): field['value'] for field in left['headers']}
            new_values = {field['name'].lower(): field['value'] for field in right['headers']}
            changed_headers[side].update(name for name in old_values.keys() | new_values.keys() if old_values.get(name) != new_values.get(name))
        if previous['response']['content'] != recorded['response']['content']:
            body_sizes.append((previous['response']['content'].get('size'), recorded['response']['content'].get('size')))
    print('Shared request changed fields:', *key, sorted(changed))
    print('  changed header names:', {side: sorted(names) for side, names in changed_headers.items()}, 'response body byte pairs:', body_sizes)
patch_okay = after[('GET', planner, 200)] == 1 and after[('GET', both, 200)] == 1 and scene == committed('.scene.json')
if patch_okay and len(sys.argv) == 3:
    target = Path(sys.argv[2]) / rel
    target.parent.mkdir(parents=True, exist_ok=True)
    with target.with_suffix('.har').open('xb') as stream:
        stream.write(captured)
raise SystemExit(0 if record_pass and replay_pass and patch_okay else 1)
