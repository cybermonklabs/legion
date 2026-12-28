from base64 import b64decode
import json
import re
import sys
import tarfile

expected = {
    f'old tab tooltip {method} with {len(ages)} prior reloads': ('TooltipPopup', ages)
    for method in ('keyboard', 'pointer') for ages in ([], [3, 2, 1])
}
expected['old tab offers retained Sign out after the account module 404'] = ('AccountActions', [])

with tarfile.open(sys.argv[1], 'r:gz') as archive:
    try:
        raw = json.load(archive.extractfile('w9-fixture/old-tab.json'))
    except (KeyError, ValueError):
        raise SystemExit('UNKNOWN: no readable Playwright report for the five old-tab cases')


def specs(suites):
    for suite in suites:
        yield from suite.get('specs', [])
        yield from specs(suite.get('suites', []))


seen = set()
status = 0
for spec in specs(raw['suites']):
    title = spec['title']
    if title not in expected or title in seen:
        raise SystemExit(f'Unexpected or duplicate scoped case: {title}')
    seen.add(title)
    runs = [result for test in spec['tests'] if test['projectName'] == 'chromium' for result in test['results']]
    if len(runs) != 1:
        print(f'{title} | UNKNOWN: expected one Chromium result, found {len(runs)}')
        status = 1
        continue
    result = runs[0]
    verdict = result['status']
    if verdict != 'passed':
        for error in result['errors']:
            first_line = error.get('message', '').partition('\n')[0]
            print(f'{title} | {verdict} | {first_line}')
        status = 1
    chunks = result['stdout']
    log = ''.join(chunk['text'] if 'text' in chunk else b64decode(chunk['buffer']).decode() for chunk in chunks)
    faults = re.findall(r'^OLD_TAB_RETENTION_FAULT (\[[^\n]+\])', log, re.M)
    hits = re.findall(r'^OLD_TAB_404 (\S+) (\S+) (\S+) (\[[^\n]*\])', log, re.M)
    bodies = re.findall(r'^OLD_TAB_HTTP_BODY (\S+) b STATIC_NOT_FOUND$', log, re.M)
    if len(faults) != 1 or len(hits) != 1:
        print(f'{title} | UNKNOWN: retained key or real HTTP 404 witness absent | retained={len(faults)} HTTP={len(hits)}')
        status = 1
        continue
    chunk, outgoing, survivor, ages = hits[0]
    module, expected_ages = expected[title]
    key = chunk.removeprefix('/')
    removed = json.loads(faults[0])
    if not chunk.startswith(f'/assets/{module}-') or outgoing == survivor or json.loads(ages) != expected_ages or key not in removed or set(removed) - {key, key + '.br', key + '.gz'}:
        print(f'{title} | invalid witness for {chunk}, {outgoing}, {survivor}, {ages}, {removed}')
        status = 1
        continue
    if bodies != [chunk]:
        print(f'{title} | browser HTTP 404 from B | separate HTTP body witness absent')
        status = 1
        continue
    print(f'{title} | {verdict.upper()} | {chunk} HTTP 404 and STATIC_NOT_FOUND from B | {outgoing} → {survivor} | removed {len(removed)} exact stored representations')
if seen != set(expected):
    print(f'UNKNOWN: missing {sorted(set(expected) - seen)}')
    status = 1
raise SystemExit(status)
