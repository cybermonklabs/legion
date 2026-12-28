from collections import Counter
import json
import re
import sys
import tarfile

archive = tarfile.open(sys.argv[1], 'r:gz')
root = 'w9-fixture/'
files = {member.name for member in archive.getmembers() if member.isfile()}


def text(relative):
    member = root + relative
    if member not in files:
        return None
    with archive.extractfile(member) as src:
        return src.read().decode()


def rows(suite, prefix=()):
    title = (*prefix, suite['title'])
    for spec in suite.get('specs', []):
        for run in spec['tests']:
            results = run['results']
            status = results[-1]['status'] if results else 'UNKNOWN'
            reason = '\n'.join(error.get('message', '') for result in results for error in result.get('errors', []))
            reason = re.sub(r'\x1b\[[0-9;]*m', '', reason)
            yield status, run['projectName'], ' › '.join((*title, spec['title'])), reason
    for child in suite.get('suites', []):
        yield from rows(child, title)


mode = sys.argv[2] if len(sys.argv) > 2 else ''
old_only = mode == '--old-tab-only'
record_only = mode == '--record-only'
outputs = ('identity', 'verdict', 'commands')
if record_only:
    outputs += ('record-wait-fixture.diff', 'har-sha256', 'har-bytes')
elif not old_only:
    outputs += ('pictures.list', 'stub-pictures.list')
    if text('timing.py'):
        outputs += ('timing-verdict',)
for path in outputs:
    print(f'[{path}]\n{text(path) or "UNKNOWN: absent or empty"}')

labels = (
    'baseline', 'attention', 'fold', 'read', 'missing', 'tooltip-role', 'tooltip-description',
    'tooltip-caller', 'tooltip-issue-popup', 'tooltip-issue-date', 'stub', 'real', 'tooltip',
    'old-tab', 'held-account', 'sign-out',
)
if old_only:
    labels = ('old-tab',)
elif record_only:
    labels = ('record-1024', 'replay-1024')
for label in labels:
    result = text(f'{label}.json')
    if result is None:
        print(f'{label}: UNKNOWN: no Playwright report')
        log = text(f'{label}.log')
        if log:
            print('\n'.join(log.strip().splitlines()[-12:]))
        continue
    report = json.loads(result)
    print(f'{label}: {report["stats"]}')
    cases = [row for suite in report['suites'] for row in rows(suite)]
    if not cases:
        print(f'{label}: UNKNOWN: zero named browser cases')
    for status, project, title, reason in cases:
        print(f'{label}: {status}\t{project}\t{title}')
        if reason:
            print(reason)
    for log_line in (text(f'{label}.log') or '').splitlines():
        if log_line.startswith(('TOOLTIP ', 'TOOLTIP_SUPPRESSED ', 'OLD_TAB_404 ', 'OLD_TAB_HTTP_BODY ', 'OLD_TAB_RETENTION_FAULT ')):
            print(log_line)

if old_only or record_only:
    raise SystemExit(0)

print('[multisets]')
reported_reads = {}
for key, json_reads in re.findall(r'^NAV_READS (\S+) (\[[^\n]+\])', text('real.log') or '', re.M):
    if key in reported_reads:
        raise SystemExit(f'Non-unique candidate request capture for {key}')
    reported_reads[key] = json.loads(json_reads)
for key in ('chromium-1440', 'chromium-1024', 'iphone-390'):
    baseline = json.loads(text(f'reads/{key}.json') or '[]')
    candidate = reported_reads.get(key, [])
    valid = bool(baseline and candidate) and all(isinstance(path, str) and path.startswith('/api/') for path in baseline + candidate)
    if not valid:
        print(key, 'UNKNOWN: missing or empty intended capture', len(baseline), len(candidate))
        continue
    before, after = Counter(baseline), Counter(candidate)
    print(key, f'baseline={len(baseline)} candidate={len(candidate)} extra={dict(after - before)} missing={dict(before - after)}', dict(sorted(after.items())))
